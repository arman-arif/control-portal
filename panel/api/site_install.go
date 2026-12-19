package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"

	"github.com/arman-arif/control-portal/panel/store"
	"github.com/arman-arif/control-portal/protocol"
)

// One-click installs: a new site that starts with an app in it. The panel
// makes the site and, for apps that need one, a database and its user, then
// queues site.install behind those jobs.

// installPlan is what an install will create besides the site.
type installPlan struct {
	App    string
	DBName string // also the database user's name; "" when the app needs no database
}

// planInstall checks that the server has what app needs, and picks names for
// what it will create. The caller has checked the app and the site's type. It writes the error response itself.
func (a *API) planInstall(w http.ResponseWriter, r *http.Request, sv store.Server, p protocol.Site, app string) (installPlan, bool) {
	plan := installPlan{App: app}
	if _, composer := protocol.ComposerPackages[app]; composer {
		if inv, ok := a.hub.Inventory(sv.ID); ok && inv.Composer == "" {
			writeError(w, http.StatusConflict, "Composer is not installed on this server; install it from the Stack tab")
			return plan, false
		}
	}
	if protocol.InstallStartCommand(app) != "" {
		if inv, ok := a.hub.Inventory(sv.ID); ok && inv.Supervisor == "" {
			writeError(w, http.StatusConflict, "Supervisor, which keeps the app running, is not installed on this server; install it from the Stack tab")
			return plan, false
		}
	}
	if !protocol.InstallNeedsDatabase(app) {
		return plan, true
	}
	if !a.checkDatabaseServer(w, sv) {
		return plan, false
	}
	ctx := r.Context()
	dbs, err := a.store.ListDatabases(ctx, accountID(r), sv.ID)
	if err != nil {
		internalError(w, err)
		return plan, false
	}
	users, err := a.store.ListDBUsers(ctx, accountID(r), sv.ID)
	if err != nil {
		internalError(w, err)
		return plan, false
	}
	taken := func(name string) bool {
		return slices.ContainsFunc(dbs, func(d store.Database) bool { return d.Name == name }) ||
			slices.ContainsFunc(users, func(u store.DBUser) bool { return u.Name == name })
	}
	prefix := "app_"
	if app == protocol.InstallWordPress {
		prefix = "wp_"
	}
	plan.DBName = installDBName(prefix, p.Domain, taken)
	if plan.DBName == "" {
		writeError(w, http.StatusConflict, "couldn't pick a free database name for "+p.Domain+"; drop an unused one first")
		return plan, false
	}
	return plan, true
}

// installDBName turns a domain into a database name nothing on the server
// uses yet, such as wp_example_com or wp_example_com_2.
func installDBName(prefix, domain string, taken func(string) bool) string {
	base := []byte(prefix)
	for i := 0; i < len(domain) && len(base) < 28; i++ {
		c := domain[i]
		if c >= 'a' && c <= 'z' || c >= '0' && c <= '9' {
			base = append(base, c)
		} else {
			base = append(base, '_')
		}
	}
	for n := 1; n <= 99; n++ {
		name := string(base)
		if n > 1 {
			name += "_" + strconv.Itoa(n)
		}
		if protocol.ValidateDBName(name) == nil && !taken(name) {
			return name
		}
	}
	return ""
}

// startInstall queues what plan needs after the site's own create job: the
// database, its user, and the install itself.
func (a *API) startInstall(r *http.Request, sv store.Server, site store.Site, plan installPlan) (store.Job, error) {
	ctx := r.Context()
	userID := accountID(r)
	p := protocol.SiteInstall{Site: a.siteParams(site), App: plan.App}
	if plan.DBName != "" {
		db, err := a.store.CreateDatabase(ctx, userID, sv.ID, plan.DBName)
		if err != nil {
			return store.Job{}, err
		}
		if _, err := a.jobs.Enqueue(ctx, userID, sv.ID, store.DatabaseRef(db.ID), protocol.ActionDBCreate, protocol.DBParams{Name: db.Name}); err != nil {
			return store.Job{}, err
		}
		user, _, status, msg := a.createDBUser(r, sv, plan.DBName, []int64{db.ID})
		if status != 0 {
			return store.Job{}, errors.New(msg)
		}
		// The site's backups take its database along.
		if err := a.store.SetSiteBackupDatabases(ctx, userID, site.ID, []int64{db.ID}); err != nil {
			return store.Job{}, err
		}
		p.Database, p.DBUser, p.DBUserID = db.Name, user.Name, user.ID
	}
	// An app that runs as a process gets its worker now; the install starts
	// it once the code is there.
	if command := protocol.InstallStartCommand(plan.App); command != "" {
		err := a.store.WithWorkerLock(ctx, site.ID, func(c store.WorkerTx) error {
			w, err := c.Create(ctx, userID, sv.ID, store.Worker{Kind: store.WorkerApp, Name: "App", Command: command, Processes: 1, StopWait: 10, Enabled: true})
			if err != nil {
				return err
			}
			p.Start = &protocol.Worker{ID: w.ID, Command: w.Command, Processes: 1, StopWait: w.StopWait, App: true}
			return nil
		})
		if err != nil {
			return store.Job{}, err
		}
	}
	if err := p.Validate(false); err != nil {
		return store.Job{}, err
	}
	return a.jobs.Enqueue(ctx, userID, sv.ID, store.SiteRef(site.ID), protocol.ActionSiteInstall, p)
}

// prepareInstall runs when an install is sent: it refuses if the database
// user it depends on wasn't set up, and adds that user's password.
func (a *API) prepareInstall(ctx context.Context, job store.Job) (json.RawMessage, error) {
	var p protocol.SiteInstall
	if err := json.Unmarshal(job.Params, &p); err != nil {
		return nil, err
	}
	if p.DBUserID == 0 {
		return job.Params, nil
	}
	status, err := a.store.DBUserStatus(ctx, p.DBUserID)
	if err != nil {
		return nil, fmt.Errorf("the database user %s is gone, so nothing was installed: %w", p.DBUser, err)
	}
	if status != store.DBActive {
		return nil, fmt.Errorf("the database user %s wasn't set up (%s), so nothing was installed", p.DBUser, status)
	}
	if p.DBPassword, err = a.dbPassword(ctx, p.DBUserID); err != nil {
		return nil, err
	}
	return json.Marshal(p)
}

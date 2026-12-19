package api

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/arman-arif/control-portal/panel/store"
	"github.com/arman-arif/control-portal/protocol"
)

type siteView struct {
	store.Site
	Dir  string `json:"dir"`  // the site's directory on the server
	Root string `json:"root"` // the directory Nginx serves
	// Certificate is what the server last reported for the site, if anything.
	Certificate *protocol.Certificate `json:"certificate"`
	// Deploys
	DeployScript        string `json:"deploy_script"`
	DefaultDeployScript bool   `json:"default_deploy_script"`
	WebhookURL          string `json:"webhook_url"`
	// RepoProvider is github, gitlab or bitbucket: whose deploy key and
	// webhook settings the repository has. RepoHostKeys are the confirmed
	// keys of a host Keel has none for.
	RepoProvider string             `json:"repo_provider"`
	RepoHost     string             `json:"repo_host"`
	RepoHostKeys []protocol.HostKey `json:"repo_host_keys"`
}

// siteParams is what the agent gets for a site.
func (a *API) siteParams(s store.Site) protocol.Site {
	p := protocol.Site{Domain: s.Domain, Aliases: s.Aliases, SystemUser: s.SystemUser, WebDir: s.WebDir, PHPVersion: s.PHPVersion, Port: s.Port, SSL: s.SSL}
	// A PHP site goes out without a type, as agents older than site types expect.
	if s.Type != protocol.SitePHP {
		p.Type = s.Type
	}
	if s.SSL || s.ACMEEmail != "" {
		p.ACME = &protocol.ACME{Email: s.ACMEEmail, Server: a.cfg.ACMEServer}
	}
	return p
}

func (a *API) viewSite(s store.Site) siteView {
	p := a.siteParams(s)
	v := siteView{Site: s, Dir: p.Dir(), Root: p.Root(), DeployScript: deployScript(s), DefaultDeployScript: s.DeployScript == nil}
	if s.RepoURL != "" {
		v.WebhookURL = a.webhookURL(s)
		v.RepoProvider, v.RepoHost = repoProvider(s.RepoURL), protocol.RepoHost(s.RepoURL)
		v.RepoHostKeys, _ = protocol.ParseHostKeys(v.RepoHost, s.RepoHostKeys)
	}
	if inv, ok := a.hub.Inventory(s.ServerID); ok {
		for _, c := range inv.Certificates {
			if c.Domain == s.Domain {
				v.Certificate = &c
				break
			}
		}
	}
	return v
}

// siteInput is the body of create and update requests. Pointers tell a field
// left out from one set to empty.
type siteInput struct {
	Domain     string    `json:"domain"`
	Type       *string   `json:"type"`
	Aliases    *[]string `json:"aliases"`
	WebDir     *string   `json:"web_dir"`
	PHPVersion *string   `json:"php_version"`
	// Install, on create only, starts the site with an app in it; one of
	// protocol.Installs.
	Install string `json:"install"`
}

func cleanNames(names []string) []string {
	out := []string{}
	for _, n := range names {
		n = strings.ToLower(strings.TrimSpace(n))
		if n != "" && !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	return out
}

// checkSiteFits refuses a site the server can't serve as far as the panel
// knows: the agent checks again when the job runs.
func (a *API) checkSiteFits(w http.ResponseWriter, r *http.Request, sv store.Server, p protocol.Site, siteID int64) bool {
	if !sv.Linked {
		writeError(w, http.StatusConflict, "this server is not linked yet")
		return false
	}
	if inv, ok := a.hub.Inventory(sv.ID); ok {
		if inv.Nginx == "" {
			writeError(w, http.StatusConflict, "Nginx is not installed on this server; install it from the Stack tab")
			return false
		}
		if p.Kind() == protocol.SiteNode && inv.NodeJS == "" {
			writeError(w, http.StatusConflict, "Node.js is not installed on this server; install it from the Stack tab")
			return false
		}
		if p.Kind() == protocol.SitePython && inv.Python == "" {
			writeError(w, http.StatusConflict, "Python is not installed on this server; install it from the Stack tab")
			return false
		}
		if p.Kind() == protocol.SitePHP && !slices.Contains(inv.PHP, p.PHPVersion) {
			writeError(w, http.StatusConflict, "PHP "+p.PHPVersion+" is not installed on this server; install it from the Stack tab")
			return false
		}
	}
	name, err := a.store.SiteNameInUse(r.Context(), sv.ID, siteID, p.Names())
	if err != nil {
		internalError(w, err)
		return false
	}
	if name != "" {
		writeError(w, http.StatusConflict, name+" is already used by another site on this server")
		return false
	}
	return true
}

func (a *API) handleListSites(w http.ResponseWriter, r *http.Request) {
	sv, ok := a.serverFromPath(w, r)
	if !ok {
		return
	}
	sites, err := a.store.ListSites(r.Context(), accountID(r), sv.ID)
	if err != nil {
		internalError(w, err)
		return
	}
	out := make([]siteView, len(sites))
	for i, s := range sites {
		out[i] = a.viewSite(s)
	}
	writeJSON(w, http.StatusOK, out)
}

func (a *API) handleCreateSite(w http.ResponseWriter, r *http.Request) {
	sv, ok := a.serverFromPath(w, r)
	if !ok {
		return
	}
	var in siteInput
	if !readJSON(w, r, &in) {
		return
	}
	p := protocol.Site{Domain: strings.ToLower(strings.TrimSpace(in.Domain)), Aliases: []string{}}
	if in.Type != nil && *in.Type != protocol.SitePHP {
		p.Type = *in.Type
	}
	if p.Kind() == protocol.SitePHP {
		p.WebDir = "public"
	}
	if p.IsApp() {
		p.Port = protocol.AppPortMin // stands in until the store picks the real one
	}
	if in.Aliases != nil {
		p.Aliases = cleanNames(*in.Aliases)
	}
	if in.WebDir != nil {
		p.WebDir = strings.Trim(strings.TrimSpace(*in.WebDir), "/")
	}
	if in.PHPVersion != nil {
		p.PHPVersion = *in.PHPVersion
	}
	if in.Install != "" {
		if !slices.Contains(protocol.Installs, in.Install) {
			writeError(w, http.StatusBadRequest, fmt.Sprintf("install must be one of %v", protocol.Installs))
			return
		}
		if p.Kind() != protocol.InstallSiteType(in.Install) {
			writeError(w, http.StatusBadRequest, in.Install+" needs a "+protocol.InstallSiteType(in.Install)+" site")
			return
		}
		p.WebDir = protocol.InstallWebDir(in.Install) // where the app keeps its public files
	}
	p.SystemUser = protocol.SystemUserBase(p.Domain)
	if err := p.Validate(); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if !a.checkSiteFits(w, r, sv, p, 0) {
		return
	}
	var plan installPlan
	if in.Install != "" {
		var ok bool
		if plan, ok = a.planInstall(w, r, sv, p, in.Install); !ok {
			return
		}
	}
	userID := accountID(r)
	site, err := a.store.CreateSite(r.Context(), userID, newSite(sv.ID, p))
	if errors.Is(err, store.ErrDomainTaken) {
		writeError(w, http.StatusConflict, p.Domain+" already has a site on this server")
		return
	} else if errors.Is(err, store.ErrNoAppPort) {
		writeError(w, http.StatusConflict, "this server has no free port left for another app")
		return
	} else if err != nil {
		internalError(w, err)
		return
	}
	job, err := a.jobs.Enqueue(r.Context(), userID, sv.ID, store.SiteRef(site.ID), protocol.ActionSiteCreate, a.siteParams(site))
	if err != nil {
		internalError(w, err)
		return
	}
	out := map[string]any{"site": a.viewSite(site), "job": job}
	if plan.App != "" {
		install, err := a.startInstall(r, sv, site, plan)
		if err != nil {
			internalError(w, err)
			return
		}
		out["install_job"], out["database"] = install, plan.DBName
	}
	writeJSON(w, http.StatusAccepted, out)
}

// newSite is the row for a site that passed Validate. An app's port is picked
// by the store, whatever p.Port holds.
func newSite(serverID int64, p protocol.Site) store.NewSite {
	n := store.NewSite{ServerID: serverID, Domain: p.Domain, Aliases: p.Aliases, SystemUserBase: p.SystemUser,
		Type: p.Kind(), WebDir: p.WebDir, PHPVersion: p.PHPVersion}
	if p.IsApp() {
		n.AppPorts = [2]int{protocol.AppPortMin, protocol.AppPortMax}
	}
	return n
}

// siteFromPath loads the site named by {id} for the current user, writing an
// error response if it cannot.
func (a *API) siteFromPath(w http.ResponseWriter, r *http.Request) (store.Site, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusNotFound, "site not found")
		return store.Site{}, false
	}
	site, err := a.store.GetSite(r.Context(), accountID(r), id)
	if isNotFound(err) {
		writeError(w, http.StatusNotFound, "site not found")
		return site, false
	} else if err != nil {
		internalError(w, err)
		return site, false
	}
	return site, true
}

func (a *API) handleGetSite(w http.ResponseWriter, r *http.Request) {
	site, ok := a.siteFromPath(w, r)
	if !ok {
		return
	}
	jobs, err := a.store.ListSiteJobs(r.Context(), accountID(r), site.ID, 20)
	if err != nil {
		internalError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, struct {
		siteView
		Jobs []store.Job `json:"jobs"`
	}{a.viewSite(site), jobs})
}

func (a *API) handleUpdateSite(w http.ResponseWriter, r *http.Request) {
	site, ok := a.siteFromPath(w, r)
	if !ok {
		return
	}
	if site.Status == store.SiteDeleting {
		writeError(w, http.StatusConflict, "this site is being deleted")
		return
	}
	var in siteInput
	if !readJSON(w, r, &in) {
		return
	}
	if in.Domain != "" && in.Domain != site.Domain {
		writeError(w, http.StatusBadRequest, "a site's domain can't be changed; add the new name as an alias, or create a new site")
		return
	}
	if in.Type != nil && *in.Type != site.Type {
		writeError(w, http.StatusBadRequest, "a site's type can't be changed; create a new site instead")
		return
	}
	p := a.siteParams(site)
	if in.Aliases != nil {
		p.Aliases = cleanNames(*in.Aliases)
	}
	if in.WebDir != nil {
		p.WebDir = strings.Trim(strings.TrimSpace(*in.WebDir), "/")
	}
	if in.PHPVersion != nil {
		p.PHPVersion = *in.PHPVersion
	}
	if err := p.Validate(); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	sv, err := a.store.GetServer(r.Context(), accountID(r), site.ServerID)
	if err != nil {
		internalError(w, err)
		return
	}
	if !a.checkSiteFits(w, r, sv, p, site.ID) {
		return
	}
	site, err = a.store.UpdateSite(r.Context(), accountID(r), site.ID, p.Aliases, p.WebDir, p.PHPVersion)
	if err != nil {
		internalError(w, err)
		return
	}
	job, err := a.jobs.Enqueue(r.Context(), accountID(r), site.ServerID, store.SiteRef(site.ID), protocol.ActionSiteUpdate, a.siteParams(site))
	if err != nil {
		internalError(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"site": a.viewSite(site), "job": job})
}

// handleDeleteSite removes the site from the server, and with
// ?delete_files=true its system user and files too. The panel forgets the
// site once the server has done that.
func (a *API) handleDeleteSite(w http.ResponseWriter, r *http.Request) {
	site, ok := a.siteFromPath(w, r)
	if !ok {
		return
	}
	p := a.siteParams(site)
	p.DeleteFiles = r.URL.Query().Get("delete_files") == "true"
	site, err := a.store.SetSiteStatus(r.Context(), accountID(r), site.ID, store.SiteDeleting)
	if err != nil {
		internalError(w, err)
		return
	}
	job, err := a.jobs.Enqueue(r.Context(), accountID(r), site.ServerID, store.SiteRef(site.ID), protocol.ActionSiteDelete, p)
	if err != nil {
		internalError(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"site": a.viewSite(site), "job": job})
}

// handleIssueSSL gets a Let's Encrypt certificate for the site and switches it
// to HTTPS. The body's email, defaulting to the account's, is the ACME
// contact for expiry notices.
func (a *API) handleIssueSSL(w http.ResponseWriter, r *http.Request) {
	site, ok := a.siteFromPath(w, r)
	if !ok {
		return
	}
	var in struct {
		Email string `json:"email"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	email := strings.TrimSpace(in.Email)
	if email == "" {
		email = userFrom(r).Email
	}
	if site.Status == store.SiteDeleting {
		writeError(w, http.StatusConflict, "this site is being deleted")
		return
	}
	p := a.siteParams(site)
	p.SSL, p.ACME = true, &protocol.ACME{Email: email, Server: a.cfg.ACMEServer}
	if err := p.Validate(); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if inv, ok := a.hub.Inventory(site.ServerID); ok && inv.Certbot == "" {
		writeError(w, http.StatusConflict, "Certbot is not installed on this server; install it from the Stack tab")
		return
	}
	site, err := a.store.StartSSL(r.Context(), accountID(r), site.ID, email)
	if err != nil {
		internalError(w, err)
		return
	}
	job, err := a.jobs.Enqueue(r.Context(), accountID(r), site.ServerID, store.SiteRef(site.ID), protocol.ActionSiteSSLIssue, p)
	if err != nil {
		internalError(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"site": a.viewSite(site), "job": job})
}

// jobFinished keeps a site's status in step with its jobs.
func (a *API) jobFinished(ctx context.Context, job store.Job) {
	// Deploys and cron runs have their own history and don't change the
	// site's status.
	if job.SiteID == nil || job.Action == protocol.ActionSiteDeploy || job.Action == protocol.ActionSiteDeployKey || job.Action == protocol.ActionCronRun {
		return
	}
	ok := job.Status == store.JobSucceeded
	var err error
	switch {
	case job.Action == protocol.ActionSiteDelete && ok:
		err = a.store.DeleteSiteRow(ctx, *job.SiteID)
	case job.Action == protocol.ActionSiteSSLIssue && ok:
		err = errors.Join(a.store.SiteSSLIssued(ctx, *job.SiteID), a.store.SiteJobFinished(ctx, *job.SiteID, store.SiteActive, ""))
	case !ok:
		err = a.store.SiteJobFinished(ctx, *job.SiteID, store.SiteFailed, job.Error)
	default:
		err = a.store.SiteJobFinished(ctx, *job.SiteID, store.SiteActive, "")
	}
	if err != nil {
		log.Printf("updating site %d after job %d: %v", *job.SiteID, job.ID, err)
	}
}

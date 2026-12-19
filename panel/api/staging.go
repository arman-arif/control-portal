package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/arman-arif/control-portal/panel/store"
	"github.com/arman-arif/control-portal/protocol"
)

// stagingDBName is the copy of a database on a staging site.
func stagingDBName(name string) string { return name + "_stg" }

// handleCreateStaging makes a staging copy of a live site on the same
// server: a new site, a copy of each of the live site's backup databases
// with a user of their own, and the live site's files from a fresh backup,
// with the copy's .env pointed at the copied databases. The steps are queued
// in order on the server; the copy is only restored if the backup worked.
func (a *API) handleCreateStaging(w http.ResponseWriter, r *http.Request) {
	live, ok := a.siteFromPath(w, r)
	if !ok {
		return
	}
	var in struct {
		Domain string `json:"domain"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	ctx, userID := r.Context(), accountID(r)
	if live.StagingOf != nil {
		writeError(w, http.StatusConflict, "this is a staging copy already")
		return
	}
	if copies, err := a.store.StagingSites(ctx, userID, live.ID); err != nil {
		internalError(w, err)
		return
	} else if len(copies) > 0 {
		writeError(w, http.StatusConflict, "this site already has a staging copy, "+copies[0].Domain)
		return
	}
	sv, err := a.store.GetServer(ctx, userID, live.ServerID)
	if err != nil {
		internalError(w, err)
		return
	}
	domain := strings.ToLower(strings.TrimSpace(in.Domain))
	if domain == "" {
		domain = "staging." + live.Domain
	}
	p := a.siteParams(live) // same type and settings; the copy gets its own port
	p.Domain, p.Aliases, p.SystemUser, p.SSL, p.ACME = domain, []string{}, protocol.SystemUserBase(domain), false, nil
	if err := p.Validate(); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if !a.checkSiteFits(w, r, sv, p, 0) {
		return
	}
	liveBackup, liveParams, err := a.siteBackupPlan(ctx, userID, live)
	if err != nil {
		writeBackupError(w, err)
		return
	}
	// Check every name before creating anything.
	existing, err := a.store.ListDatabases(ctx, userID, sv.ID)
	if err != nil {
		internalError(w, err)
		return
	}
	renames := map[string]string{}
	for _, name := range liveBackup.Databases {
		stg := stagingDBName(name)
		if err := protocol.ValidateDBName(stg); err != nil {
			writeError(w, http.StatusBadRequest, "the database "+name+" has too long a name for a staging copy "+stg)
			return
		}
		if slices.ContainsFunc(existing, func(d store.Database) bool { return d.Name == stg }) {
			writeError(w, http.StatusConflict, "this server already has a database "+stg+"; drop it first")
			return
		}
		renames[name] = stg
	}
	stgUser := fmt.Sprintf("stg%d", live.ID)
	if users, err := a.store.ListDBUsers(ctx, userID, sv.ID); err != nil {
		internalError(w, err)
		return
	} else if slices.ContainsFunc(users, func(u store.DBUser) bool { return u.Name == stgUser }) {
		writeError(w, http.StatusConflict, "this server already has a database user "+stgUser+"; delete it first")
		return
	}

	site, err := a.store.CreateSite(ctx, userID, newSite(sv.ID, p))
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
	if err := a.store.SetStagingOf(ctx, site.ID, live.ID); err != nil {
		internalError(w, err)
		return
	}
	site.StagingOf = &live.ID
	if _, err := a.jobs.Enqueue(ctx, userID, sv.ID, store.SiteRef(site.ID), protocol.ActionSiteCreate, a.siteParams(site)); err != nil {
		internalError(w, err)
		return
	}
	restore := protocol.BackupRestore{}
	var stgIDs []int64
	for _, name := range liveBackup.Databases {
		db, err := a.store.CreateDatabase(ctx, userID, sv.ID, renames[name])
		if err != nil {
			internalError(w, err)
			return
		}
		if _, err := a.jobs.Enqueue(ctx, userID, sv.ID, store.DatabaseRef(db.ID), protocol.ActionDBCreate, protocol.DBParams{Name: db.Name}); err != nil {
			internalError(w, err)
			return
		}
		stgIDs = append(stgIDs, db.ID)
		restore.Databases = append(restore.Databases, protocol.BackupDBTarget{Name: name, Into: db.Name})
	}
	if len(stgIDs) > 0 {
		user, _, status, msg := a.createDBUser(r, sv, stgUser, stgIDs)
		if status != 0 {
			writeError(w, status, msg)
			return
		}
		restore.Env = &protocol.EnvDBRewrite{Renames: renames, User: stgUser, UserID: user.ID}
		if err := a.store.SetSiteBackupDatabases(ctx, userID, site.ID, stgIDs); err != nil {
			internalError(w, err)
			return
		}
	}
	backup, _, err := a.makeBackup(ctx, userID, liveBackup, liveParams, nil)
	if err != nil {
		writeBackupError(w, err)
		return
	}
	sp := a.siteParams(site)
	restore.Location, restore.Site, restore.RequiresBackups = backup.Location, &sp, []int64{backup.ID}
	if err := restore.Validate(); err != nil {
		internalError(w, err)
		return
	}
	// Like every restore, the copy doesn't change a site's status; its job
	// shows how it went.
	job, err := a.jobs.Enqueue(ctx, userID, sv.ID, store.JobRef{}, protocol.ActionBackupRestore, restore)
	if err != nil {
		internalError(w, err)
		return
	}
	if err := a.store.SetStagingJob(ctx, site.ID, job.ID); err != nil {
		internalError(w, err)
		return
	}
	site.StagingJobID = &job.ID
	writeJSON(w, http.StatusAccepted, map[string]any{"site": a.viewSite(site), "backup": backup, "job": job})
}

func (a *API) handleListStaging(w http.ResponseWriter, r *http.Request) {
	live, ok := a.siteFromPath(w, r)
	if !ok {
		return
	}
	copies, err := a.store.StagingSites(r.Context(), accountID(r), live.ID)
	if err != nil {
		internalError(w, err)
		return
	}
	views := make([]siteView, 0, len(copies))
	for _, c := range copies {
		views = append(views, a.viewSite(c))
	}
	writeJSON(w, http.StatusOK, views)
}

// handlePushStaging puts a staging copy's files and chosen databases onto
// its live site. Live's .env is always kept. Live is backed up first, and
// the push only goes ahead if that backup worked, so it can be undone with
// Restore.
func (a *API) handlePushStaging(w http.ResponseWriter, r *http.Request) {
	staging, ok := a.siteFromPath(w, r)
	if !ok {
		return
	}
	var in struct {
		Confirm   string   `json:"confirm"`
		Files     bool     `json:"files"`
		Databases []string `json:"databases"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	ctx, userID := r.Context(), accountID(r)
	if staging.StagingOf == nil {
		writeError(w, http.StatusBadRequest, "this site isn't a staging copy")
		return
	}
	live, err := a.store.GetSite(ctx, userID, *staging.StagingOf)
	if err != nil {
		internalError(w, err)
		return
	}
	if in.Confirm != live.Domain {
		writeError(w, http.StatusBadRequest, "type "+live.Domain+" to confirm the push")
		return
	}
	if !in.Files && len(in.Databases) == 0 {
		writeError(w, http.StatusBadRequest, "choose what to push")
		return
	}
	liveBackup, liveParams, err := a.siteBackupPlan(ctx, userID, live)
	if err != nil {
		writeBackupError(w, err)
		return
	}
	stgBackup, stgParams, err := a.siteBackupPlan(ctx, userID, staging)
	if err != nil {
		writeBackupError(w, err)
		return
	}
	existing, err := a.store.ListDatabases(ctx, userID, live.ServerID)
	if err != nil {
		internalError(w, err)
		return
	}
	push := protocol.BackupRestore{KeepEnv: true}
	for _, stg := range in.Databases {
		name, isCopy := strings.CutSuffix(stg, "_stg")
		if !isCopy || !slices.Contains(stgBackup.Databases, stg) {
			writeError(w, http.StatusBadRequest, stg+" isn't one of the staging copy's databases")
			return
		}
		i := slices.IndexFunc(existing, func(d store.Database) bool { return d.Name == name })
		if i < 0 || existing[i].Status != store.DBActive {
			writeError(w, http.StatusConflict, "the live database "+name+" doesn't exist or isn't ready")
			return
		}
		push.Databases = append(push.Databases, protocol.BackupDBTarget{Name: stg, Into: name})
	}
	if in.Files {
		push.Site = liveParams
	}
	// Live first: the push waits for this backup and won't run without it.
	liveB, _, err := a.makeBackup(ctx, userID, liveBackup, liveParams, nil)
	if err != nil {
		writeBackupError(w, err)
		return
	}
	stgB, _, err := a.makeBackup(ctx, userID, stgBackup, stgParams, nil)
	if err != nil {
		writeBackupError(w, err)
		return
	}
	push.Location, push.RequiresBackups = stgB.Location, []int64{liveB.ID, stgB.ID}
	if err := push.Validate(); err != nil {
		internalError(w, err)
		return
	}
	// Not tied to the live site: a push refused before it was sent must not
	// mark live as failed.
	job, err := a.jobs.Enqueue(ctx, userID, live.ServerID, store.JobRef{}, protocol.ActionBackupRestore, push)
	if err != nil {
		internalError(w, err)
		return
	}
	if err := a.store.SetStagingJob(ctx, staging.ID, job.ID); err != nil {
		internalError(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"live_backup": liveB, "job": job})
}

// prepareRestore runs when a restore job is sent: it refuses if a backup the
// restore depends on didn't succeed, and adds the staging user's password.
func (a *API) prepareRestore(ctx context.Context, params map[string]json.RawMessage) error {
	if raw, ok := params["requires_backups"]; ok {
		var ids []int64
		if err := json.Unmarshal(raw, &ids); err != nil {
			return err
		}
		for _, id := range ids {
			b, err := a.store.BackupByID(ctx, id)
			if err != nil {
				return fmt.Errorf("a backup it depends on is gone: %w", err)
			}
			if b.Status != store.BackupReady {
				return fmt.Errorf("the backup of %s made for it didn't succeed (%s), so nothing was changed", b.Label, b.Error)
			}
		}
	}
	if raw, ok := params["env"]; ok {
		var env protocol.EnvDBRewrite
		if err := json.Unmarshal(raw, &env); err != nil {
			return err
		}
		pw, err := a.dbPassword(ctx, env.UserID)
		if err != nil {
			return fmt.Errorf("the staging database user's password: %w", err)
		}
		env.Password = pw
		if params["env"], err = json.Marshal(env); err != nil {
			return err
		}
	}
	return nil
}

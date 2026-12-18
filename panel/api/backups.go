package api

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strconv"
	"time"

	"github.com/arman-arif/control-portal/panel/store"
	"github.com/arman-arif/control-portal/protocol"
)

const backupListLimit = 100

type siteBackupsView struct {
	Backups []store.Backup `json:"backups"`
	// Databases are backed up with the site; Available are all the
	// databases on its server that could be.
	Databases []store.Database `json:"databases"`
	Available []store.Database `json:"available"`
}

func (a *API) handleListSiteBackups(w http.ResponseWriter, r *http.Request) {
	site, ok := a.siteFromPath(w, r)
	if !ok {
		return
	}
	ctx, userID := r.Context(), userFrom(r).ID
	backups, err := a.store.ListSiteBackups(ctx, userID, site.ID, backupListLimit)
	if err != nil {
		internalError(w, err)
		return
	}
	chosen, err := a.store.SiteBackupDatabases(ctx, userID, site.ID)
	if err != nil {
		internalError(w, err)
		return
	}
	available, err := a.store.ListDatabases(ctx, userID, site.ServerID)
	if err != nil {
		internalError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, siteBackupsView{Backups: backups, Databases: chosen, Available: available})
}

func (a *API) handleSetSiteBackupDatabases(w http.ResponseWriter, r *http.Request) {
	site, ok := a.siteFromPath(w, r)
	if !ok {
		return
	}
	var in struct {
		DatabaseIDs []int64 `json:"database_ids"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	if err := a.store.SetSiteBackupDatabases(r.Context(), userFrom(r).ID, site.ID, in.DatabaseIDs); isNotFound(err) {
		writeError(w, http.StatusBadRequest, "pick databases on this site's server")
		return
	} else if err != nil {
		internalError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *API) handleCreateSiteBackup(w http.ResponseWriter, r *http.Request) {
	site, ok := a.siteFromPath(w, r)
	if !ok {
		return
	}
	ctx, userID := r.Context(), userFrom(r).ID
	if site.Status != store.SiteActive {
		writeError(w, http.StatusConflict, "the site can be backed up once it is active")
		return
	}
	dbs, err := a.store.SiteBackupDatabases(ctx, userID, site.ID)
	if err != nil {
		internalError(w, err)
		return
	}
	names := make([]string, 0, len(dbs))
	for _, d := range dbs {
		if d.Status != store.DBActive {
			writeError(w, http.StatusConflict, "the database "+d.Name+" isn't ready; wait for it or take it out of the site's backups")
			return
		}
		names = append(names, d.Name)
	}
	if len(names) > 0 {
		if inv, ok := a.hub.Inventory(site.ServerID); ok && inv.MySQL == "" && inv.MariaDB == "" {
			writeError(w, http.StatusConflict, "neither MySQL nor MariaDB is installed on this server, so its databases can't be backed up")
			return
		}
	}
	p := a.siteParams(site)
	a.startBackup(w, r, store.NewBackup{
		ServerID: site.ServerID, Kind: protocol.BackupKindSite, SiteID: &site.ID, Label: site.Domain, Databases: names,
	}, &p)
}

func (a *API) handleListDatabaseBackups(w http.ResponseWriter, r *http.Request) {
	db, ok := a.databaseFromPath(w, r)
	if !ok {
		return
	}
	backups, err := a.store.ListDatabaseBackups(r.Context(), userFrom(r).ID, db.ID, backupListLimit)
	if err != nil {
		internalError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"backups": backups})
}

func (a *API) handleCreateDatabaseBackup(w http.ResponseWriter, r *http.Request) {
	db, ok := a.databaseFromPath(w, r)
	if !ok {
		return
	}
	if db.Status != store.DBActive {
		writeError(w, http.StatusConflict, "the database can be backed up once it is active")
		return
	}
	sv, err := a.store.GetServer(r.Context(), userFrom(r).ID, db.ServerID)
	if err != nil {
		internalError(w, err)
		return
	}
	if !a.checkDatabaseServer(w, sv) {
		return
	}
	a.startBackup(w, r, store.NewBackup{
		ServerID: db.ServerID, Kind: protocol.BackupKindDatabase, DatabaseID: &db.ID, Label: db.Name, Databases: []string{db.Name},
	}, nil)
}

// startBackup records a backup, queues its job and answers with both.
func (a *API) startBackup(w http.ResponseWriter, r *http.Request, nb store.NewBackup, site *protocol.Site) {
	ctx, userID := r.Context(), userFrom(r).ID
	suffix := make([]byte, 4)
	rand.Read(suffix)
	nb.Location = protocol.BackupLocation(nb.ServerID, nb.Kind, nb.Label, time.Now(), hex.EncodeToString(suffix))
	params := protocol.Backup{Location: nb.Location, Site: site, Databases: nb.Databases}
	if err := params.Validate(); err != nil {
		internalError(w, err)
		return
	}
	backup, job, err := a.store.CreateBackupJob(ctx, userID, nb, protocol.ActionBackupCreate, mustJSON(params))
	if errors.Is(err, store.ErrBackupPending) {
		writeError(w, http.StatusConflict, "a backup of this "+nb.Kind+" is already being made")
		return
	} else if err != nil {
		internalError(w, err)
		return
	}
	a.jobs.Dispatch(ctx, nb.ServerID)
	writeJSON(w, http.StatusAccepted, map[string]any{"backup": backup, "job": job})
}

// handleListServerBackups lists a server's backups, those of deleted sites
// and databases included, which have no other page.
func (a *API) handleListServerBackups(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusNotFound, "server not found")
		return
	}
	ctx, userID := r.Context(), userFrom(r).ID
	if _, err := a.store.GetServer(ctx, userID, id); isNotFound(err) {
		writeError(w, http.StatusNotFound, "server not found")
		return
	} else if err != nil {
		internalError(w, err)
		return
	}
	backups, err := a.store.ListServerBackups(ctx, userID, id, 500)
	if err != nil {
		internalError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"backups": backups})
}

func (a *API) handleDeleteBackup(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusNotFound, "backup not found")
		return
	}
	ctx, userID := r.Context(), userFrom(r).ID
	b, err := a.store.GetBackup(ctx, userID, id)
	if isNotFound(err) {
		writeError(w, http.StatusNotFound, "backup not found")
		return
	} else if err != nil {
		internalError(w, err)
		return
	}
	// Only the location the panel recorded is ever deleted.
	b, job, err := a.store.StartBackupDelete(ctx, userID, b.ID, protocol.ActionBackupDelete, mustJSON(protocol.Backup{Location: b.Location}))
	if isNotFound(err) {
		writeError(w, http.StatusConflict, "this backup is still being made or already being deleted")
		return
	} else if err != nil {
		internalError(w, err)
		return
	}
	a.jobs.Dispatch(ctx, b.ServerID)
	writeJSON(w, http.StatusAccepted, map[string]any{"backup": b, "job": job})
}

// backupJobFinished records what a backup job did.
func (a *API) backupJobFinished(ctx context.Context, job store.Job) {
	if job.BackupID == nil {
		return
	}
	ok := job.Status == store.JobSucceeded
	var err error
	switch job.Action {
	case protocol.ActionBackupCreate:
		var m protocol.BackupManifest
		if ok {
			if jerr := json.Unmarshal(job.Result, &m); jerr != nil || m.Format != protocol.BackupFormat || len(m.Files) == 0 {
				ok, job.Error = false, "the agent returned no usable manifest"
			}
		}
		var manifest json.RawMessage
		if ok {
			manifest = job.Result
		}
		err = a.store.BackupMade(ctx, *job.BackupID, ok, job.Error, m.Size(), manifest)
	case protocol.ActionBackupDelete:
		if ok {
			err = a.store.DeleteBackupRow(ctx, *job.BackupID)
		} else {
			err = a.store.BackupDeleteFailed(ctx, *job.BackupID, job.Error)
		}
	default:
		err = errors.New("unexpected action " + job.Action)
	}
	if err != nil {
		log.Printf("updating backup %d after job %d: %v", *job.BackupID, job.ID, err)
	}
}

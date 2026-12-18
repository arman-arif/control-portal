package api

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"slices"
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

// backupRefusal is why a backup can't be made now, in words for the user.
type backupRefusal struct {
	status int
	msg    string
}

func (e *backupRefusal) Error() string { return e.msg }

func refuse(status int, msg string) error { return &backupRefusal{status: status, msg: msg} }

func writeBackupError(w http.ResponseWriter, err error) {
	var r *backupRefusal
	if errors.As(err, &r) {
		writeError(w, r.status, r.msg)
		return
	}
	internalError(w, err)
}

// siteBackupPlan checks a site can be backed up now and describes the backup.
func (a *API) siteBackupPlan(ctx context.Context, userID int64, site store.Site) (store.NewBackup, *protocol.Site, error) {
	if site.Status != store.SiteActive {
		return store.NewBackup{}, nil, refuse(http.StatusConflict, "the site can be backed up once it is active")
	}
	dbs, err := a.store.SiteBackupDatabases(ctx, userID, site.ID)
	if err != nil {
		return store.NewBackup{}, nil, err
	}
	names := make([]string, 0, len(dbs))
	for _, d := range dbs {
		if d.Status != store.DBActive {
			return store.NewBackup{}, nil, refuse(http.StatusConflict, "the database "+d.Name+" isn't ready; wait for it or take it out of the site's backups")
		}
		names = append(names, d.Name)
	}
	if len(names) > 0 {
		if inv, ok := a.hub.Inventory(site.ServerID); ok && inv.MySQL == "" && inv.MariaDB == "" {
			return store.NewBackup{}, nil, refuse(http.StatusConflict, "neither MySQL nor MariaDB is installed on this server, so its databases can't be backed up")
		}
	}
	p := a.siteParams(site)
	return store.NewBackup{ServerID: site.ServerID, Kind: protocol.BackupKindSite, SiteID: &site.ID, Label: site.Domain, Databases: names}, &p, nil
}

// databaseBackupPlan checks a database can be backed up now and describes the
// backup.
func (a *API) databaseBackupPlan(ctx context.Context, userID int64, db store.Database) (store.NewBackup, error) {
	if db.Status != store.DBActive {
		return store.NewBackup{}, refuse(http.StatusConflict, "the database can be backed up once it is active")
	}
	sv, err := a.store.GetServer(ctx, userID, db.ServerID)
	if err != nil {
		return store.NewBackup{}, err
	}
	if !sv.Linked {
		return store.NewBackup{}, refuse(http.StatusConflict, "this server is not linked yet")
	}
	if inv, ok := a.hub.Inventory(sv.ID); ok && inv.MySQL == "" && inv.MariaDB == "" {
		return store.NewBackup{}, refuse(http.StatusConflict, "neither MySQL nor MariaDB is installed on this server; install one from the Stack tab")
	}
	return store.NewBackup{ServerID: db.ServerID, Kind: protocol.BackupKindDatabase, DatabaseID: &db.ID, Label: db.Name, Databases: []string{db.Name}}, nil
}

// makeBackup records a backup and queues its job, in the given storage or on
// the server when destinationID is nil.
func (a *API) makeBackup(ctx context.Context, userID int64, nb store.NewBackup, site *protocol.Site, destinationID *int64) (store.Backup, store.Job, error) {
	var storage *protocol.S3Storage
	if destinationID != nil {
		d, err := a.store.GetDestination(ctx, userID, *destinationID)
		if isNotFound(err) {
			return store.Backup{}, store.Job{}, refuse(http.StatusBadRequest, "unknown backup storage")
		} else if err != nil {
			return store.Backup{}, store.Job{}, err
		}
		storage, nb.DestinationID = destinationStorage(d), &d.ID
	}
	suffix := make([]byte, 4)
	rand.Read(suffix)
	nb.Location = protocol.BackupLocation(nb.ServerID, nb.Kind, nb.Label, time.Now(), hex.EncodeToString(suffix))
	params := protocol.Backup{Location: nb.Location, Site: site, Databases: nb.Databases, Storage: storage}
	if err := params.Validate(); err != nil {
		return store.Backup{}, store.Job{}, err
	}
	backup, job, err := a.store.CreateBackupJob(ctx, userID, nb, protocol.ActionBackupCreate, mustJSON(params))
	if errors.Is(err, store.ErrBackupPending) {
		return store.Backup{}, store.Job{}, refuse(http.StatusConflict, "a backup of this "+nb.Kind+" is already being made")
	} else if err != nil {
		return store.Backup{}, store.Job{}, err
	}
	a.jobs.Dispatch(ctx, nb.ServerID)
	return backup, job, nil
}

// readDestination reads the optional destination_id of a Back up now request.
func readDestination(w http.ResponseWriter, r *http.Request) (*int64, bool) {
	var in struct {
		DestinationID *int64 `json:"destination_id"`
	}
	if r.ContentLength != 0 && !readJSON(w, r, &in) {
		return nil, false
	}
	return in.DestinationID, true
}

func (a *API) handleCreateSiteBackup(w http.ResponseWriter, r *http.Request) {
	site, ok := a.siteFromPath(w, r)
	if !ok {
		return
	}
	dest, ok := readDestination(w, r)
	if !ok {
		return
	}
	ctx, userID := r.Context(), userFrom(r).ID
	nb, p, err := a.siteBackupPlan(ctx, userID, site)
	if err != nil {
		writeBackupError(w, err)
		return
	}
	backup, job, err := a.makeBackup(ctx, userID, nb, p, dest)
	if err != nil {
		writeBackupError(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"backup": backup, "job": job})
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
	dest, ok := readDestination(w, r)
	if !ok {
		return
	}
	ctx, userID := r.Context(), userFrom(r).ID
	nb, err := a.databaseBackupPlan(ctx, userID, db)
	if err != nil {
		writeBackupError(w, err)
		return
	}
	backup, job, err := a.makeBackup(ctx, userID, nb, nil, dest)
	if err != nil {
		writeBackupError(w, err)
		return
	}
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
	if b.Storage == "s3" && b.Status == store.BackupFailed && b.RestoreStatus == nil {
		// A failed backup removed what it had uploaded; there is nothing to
		// reach the bucket for, which may be why it failed.
		if err := a.store.DeleteBackupRow(ctx, b.ID); err != nil {
			internalError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"deleted": true})
		return
	}
	if b.Storage == "s3" {
		a.deleteBucketBackup(w, r, b)
		return
	}
	// A local backup is on its server's disk, and gone with its server.
	b, job, err := a.store.StartBackupDelete(ctx, userID, b.ID, protocol.ActionBackupDelete, mustJSON(protocol.Backup{Location: b.Location}))
	if isNotFound(err) {
		writeError(w, http.StatusConflict, "this backup is still being made, restored or already being deleted")
		return
	} else if err != nil {
		internalError(w, err)
		return
	}
	a.jobs.Dispatch(ctx, *b.ServerID)
	writeJSON(w, http.StatusAccepted, map[string]any{"backup": b, "job": job})
}

// deleteBucketBackup deletes a backup in a bucket from the panel, so it can
// be deleted even after its server is gone.
func (a *API) deleteBucketBackup(w http.ResponseWriter, r *http.Request, b store.Backup) {
	if err := a.deleteFromBucket(r.Context(), userFrom(r).ID, b); err != nil {
		writeBackupError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": true})
}

// deleteFromBucket removes a backup's objects, only those under its own
// recorded location, then its row.
func (a *API) deleteFromBucket(ctx context.Context, userID int64, b store.Backup) error {
	st, err := a.destinationWithSecret(ctx, userID, *b.DestinationID)
	if err != nil {
		return err
	}
	b, err = a.store.MarkBackupDeleting(ctx, userID, b.ID)
	if isNotFound(err) {
		return refuse(http.StatusConflict, "this backup is still being made, restored or already being deleted")
	} else if err != nil {
		return err
	}
	dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
	defer cancel()
	if err := a.cfg.DeleteFromStorage(dctx, st, b.Location); err != nil {
		msg := "deleting from the storage failed: " + err.Error()
		if ferr := a.store.BackupDeleteFailed(dctx, b.ID, msg); ferr != nil {
			log.Printf("recording failed delete of backup %d: %v", b.ID, ferr)
		}
		return refuse(http.StatusBadGateway, msg)
	}
	return a.store.DeleteBackupRow(dctx, b.ID)
}

// handleRestoreBackup restores a ready backup onto its own site and the
// databases of the same names on its server. Like deleting a site, it needs
// the site's domain or the database's name typed as confirmation.
func (a *API) handleRestoreBackup(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusNotFound, "backup not found")
		return
	}
	var in struct {
		Confirm   string   `json:"confirm"`
		Files     bool     `json:"files"`
		KeepEnv   bool     `json:"keep_env"`
		Databases []string `json:"databases"`
	}
	if !readJSON(w, r, &in) {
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
	if b.Status != store.BackupReady {
		writeError(w, http.StatusConflict, "only a finished backup can be restored")
		return
	}
	if b.ServerID == nil {
		writeError(w, http.StatusConflict, "the server of this backup was removed; a backup is restored onto the server it came from")
		return
	}
	serverID := *b.ServerID
	if in.Confirm != b.Label {
		writeError(w, http.StatusBadRequest, "type "+b.Label+" to confirm the restore")
		return
	}
	storage, err := a.backupStorage(ctx, userID, b)
	if err != nil {
		internalError(w, err)
		return
	}
	params := protocol.BackupRestore{Location: b.Location, Storage: storage, KeepEnv: in.KeepEnv}
	if in.Files {
		if b.Kind != protocol.BackupKindSite {
			writeError(w, http.StatusBadRequest, "a database backup has no files")
			return
		}
		site, ok := a.restoreTarget(w, r, b)
		if !ok {
			return
		}
		if site.Status != store.SiteActive {
			writeError(w, http.StatusConflict, "the site can be restored once it is active")
			return
		}
		p := a.siteParams(site)
		params.Site = &p
	}
	if len(in.Databases) > 0 {
		dbs, err := a.store.ListDatabases(ctx, userID, serverID)
		if err != nil {
			internalError(w, err)
			return
		}
		for _, name := range in.Databases {
			if !slices.Contains(b.Databases, name) {
				writeError(w, http.StatusBadRequest, "the backup holds no database "+name)
				return
			}
			i := slices.IndexFunc(dbs, func(d store.Database) bool { return d.Name == name })
			if i < 0 {
				writeError(w, http.StatusConflict, "the database "+name+" no longer exists on this server; create it again first")
				return
			}
			if dbs[i].Status != store.DBActive {
				writeError(w, http.StatusConflict, "the database "+name+" isn't ready")
				return
			}
			params.Databases = append(params.Databases, protocol.BackupDBTarget{Name: name, Into: name})
		}
		if inv, ok := a.hub.Inventory(serverID); ok && inv.MySQL == "" && inv.MariaDB == "" {
			writeError(w, http.StatusConflict, "neither MySQL nor MariaDB is installed on this server")
			return
		}
	}
	if err := params.Validate(); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	b, job, err := a.store.StartRestore(ctx, userID, b.ID, protocol.ActionBackupRestore, mustJSON(params))
	if errors.Is(err, store.ErrRestorePending) {
		writeError(w, http.StatusConflict, err.Error())
		return
	} else if isNotFound(err) {
		writeError(w, http.StatusConflict, "only a finished backup can be restored")
		return
	} else if err != nil {
		internalError(w, err)
		return
	}
	a.jobs.Dispatch(ctx, serverID)
	writeJSON(w, http.StatusAccepted, map[string]any{"backup": b, "job": job})
}

// restoreTarget finds the site a backup's files go back to: its own site,
// or, once that was deleted, a site created again on the same server with the
// same domain.
func (a *API) restoreTarget(w http.ResponseWriter, r *http.Request, b store.Backup) (store.Site, bool) {
	ctx, userID := r.Context(), userFrom(r).ID
	if b.SiteID != nil {
		site, err := a.store.GetSite(ctx, userID, *b.SiteID)
		if err != nil {
			internalError(w, err)
			return site, false
		}
		return site, true
	}
	sites, err := a.store.ListSites(ctx, userID, *b.ServerID)
	if err != nil {
		internalError(w, err)
		return store.Site{}, false
	}
	for _, s := range sites {
		if s.Domain == b.Label {
			return s, true
		}
	}
	writeError(w, http.StatusConflict, "the site "+b.Label+" was deleted; create it again on this server, then restore its files into it")
	return store.Site{}, false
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
		if b, berr := a.store.BackupByID(ctx, *job.BackupID); err == nil && berr == nil && b.Scheduled {
			a.scheduledBackupDone(ctx, b)
		}
	case protocol.ActionBackupRestore:
		err = a.store.RestoreFinished(ctx, *job.BackupID, ok)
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

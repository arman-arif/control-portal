package api

import (
	"context"
	"errors"
	"log"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/arman-arif/control-portal/panel/hub"
	"github.com/arman-arif/control-portal/panel/store"
	"github.com/arman-arif/control-portal/protocol"
)

// Cron jobs live in the panel and are written to the server whole, one file
// per system user, each time they change. A change is committed only once
// the agent has written the file, so the two never disagree.

// apiError carries an HTTP status out of a store transaction.
type apiError struct {
	status int
	msg    string
}

func (e *apiError) Error() string { return e.msg }

func writeAPIError(w http.ResponseWriter, err error) {
	var ae *apiError
	if errors.As(err, &ae) {
		writeError(w, ae.status, ae.msg)
		return
	}
	internalError(w, err)
}

// agentError turns a failed direct job into a message, pointing at an
// agent update when the agent doesn't know the action yet.
func agentError(res protocol.JobResult) *apiError {
	if strings.HasPrefix(res.Error, "unsupported action") {
		return &apiError{http.StatusUnprocessableEntity, "this server's agent is too old for this; update the agent (re-run the install command on the server)"}
	}
	return &apiError{http.StatusUnprocessableEntity, res.Error}
}

// runToolJob sends a direct job and returns its result, or an apiError when
// the agent can't be reached or refuses.
func (a *API) runToolJob(ctx context.Context, serverID int64, job protocol.Job) (protocol.JobResult, error) {
	res, err := a.hub.RunJob(ctx, serverID, job)
	if errors.Is(err, hub.ErrOffline) {
		return res, &apiError{http.StatusConflict, "the server is offline; try again once it is back"}
	} else if err != nil {
		return res, &apiError{http.StatusGatewayTimeout, "the server did not answer in time"}
	}
	if !res.OK {
		return res, agentError(res)
	}
	return res, nil
}

// cronSite is the site a cron job runs for, nil for root.
func (a *API) cronSite(ctx context.Context, userID int64, siteID *int64) (*protocol.Site, error) {
	if siteID == nil {
		return nil, nil
	}
	site, err := a.store.GetSite(ctx, userID, *siteID)
	if err != nil {
		return nil, err
	}
	p := a.siteParams(site)
	return &p, nil
}

// syncCron writes one user's enabled jobs to the server and records the
// change in the server's job history. Root's file is empty (removed) while
// root tools are off, so the file always follows both the rows and the
// switch.
func (a *API) syncCron(ctx context.Context, c store.CronTx, userID, serverID int64, siteID *int64, change string, cronID int64) error {
	site, err := a.cronSite(ctx, userID, siteID)
	if err != nil {
		return err
	}
	jobs, err := c.Enabled(ctx, siteID)
	if err != nil {
		return err
	}
	if siteID == nil {
		if on, err := c.RootTools(ctx); err != nil {
			return err
		} else if !on {
			jobs = nil
		}
	}
	p := protocol.CronSync{Site: site, Entries: make([]protocol.CronEntry, len(jobs))}
	for i, j := range jobs {
		p.Entries[i] = protocol.CronEntry{ID: j.ID, Schedule: j.Schedule, Command: j.Command}
	}
	if err := p.Validate(); err != nil {
		return &apiError{http.StatusBadRequest, err.Error()}
	}
	res, err := a.runToolJob(ctx, serverID, protocol.Job{Action: protocol.ActionCronSync, Params: mustJSON(p)})
	var ae *apiError
	if err == nil || errors.As(err, &ae) && ae.status == http.StatusUnprocessableEntity {
		ref := store.JobRef{}
		if siteID != nil {
			ref = store.SiteRef(*siteID)
		}
		params := mustJSON(map[string]any{"user": protocol.CronUser(site), "change": change, "cron_job": cronID, "jobs": len(jobs)})
		if rerr := a.store.RecordJob(ctx, userID, serverID, ref, protocol.ActionCronSync, params, res.OK, res.Error); rerr != nil {
			log.Printf("recording cron change on server %d: %v", serverID, rerr)
		}
	}
	return err
}

type cronInput struct {
	SiteID      *int64 `json:"site_id"`
	Schedule    string `json:"schedule"`
	Command     string `json:"command"`
	Description string `json:"description"`
	Enabled     *bool  `json:"enabled"`
}

func (in *cronInput) validate() error {
	in.Schedule = strings.Join(strings.Fields(in.Schedule), " ")
	in.Description = strings.TrimSpace(in.Description)
	if err := protocol.ValidateCronSchedule(in.Schedule); err != nil {
		return err
	}
	if err := protocol.ValidateCronCommand(in.Command); err != nil {
		return err
	}
	if utf8.RuneCountInString(in.Description) > 200 || strings.ContainsAny(in.Description, "\r\n") {
		return errors.New("the description must be one line of at most 200 characters")
	}
	return nil
}

func (a *API) handleListCron(w http.ResponseWriter, r *http.Request) {
	sv, ok := a.serverFromPath(w, r)
	if !ok {
		return
	}
	jobs, err := a.store.ListCronJobs(r.Context(), accountID(r), sv.ID)
	if err != nil {
		internalError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"root_tools": sv.RootTools, "jobs": jobs})
}

func (a *API) handleCreateCron(w http.ResponseWriter, r *http.Request) {
	sv, ok := a.serverFromPath(w, r)
	if !ok {
		return
	}
	var in cronInput
	if !readJSON(w, r, &in) {
		return
	}
	// Root's cron is the server's, not a site's.
	if in.SiteID == nil && !a.allow(w, r, capServer) {
		return
	}
	if err := in.validate(); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if !sv.Linked {
		writeError(w, http.StatusConflict, "this server is not linked yet")
		return
	}
	account := accountID(r)
	if in.SiteID != nil {
		site, err := a.store.GetSite(r.Context(), account, *in.SiteID)
		if isNotFound(err) || err == nil && site.ServerID != sv.ID {
			writeError(w, http.StatusBadRequest, "that site is not on this server")
			return
		} else if err != nil {
			internalError(w, err)
			return
		}
		if site.Status == store.SiteDeleting {
			writeError(w, http.StatusConflict, "this site is being deleted")
			return
		}
	}
	enabled := in.Enabled == nil || *in.Enabled
	var id int64
	err := a.store.WithCronLock(r.Context(), sv.ID, func(c store.CronTx) error {
		if in.SiteID == nil {
			on, err := c.RootTools(r.Context())
			if err != nil {
				return err
			}
			if !on {
				return &apiError{http.StatusForbidden, "root cron jobs need root tools; turn them on in the server's Overview"}
			}
		}
		var err error
		id, err = c.Create(r.Context(), account, in.SiteID, in.Schedule, in.Command, in.Description, enabled)
		if err != nil || !enabled {
			return err
		}
		return a.syncCron(r.Context(), c, account, sv.ID, in.SiteID, "create", id)
	})
	if err != nil {
		writeAPIError(w, err)
		return
	}
	job, err := a.store.GetCronJob(r.Context(), account, id)
	if err != nil {
		internalError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, job)
}

// cronFromPath loads the cron job named by {id} and its server.
func (a *API) cronFromPath(w http.ResponseWriter, r *http.Request) (store.CronJob, store.Server, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusNotFound, "cron job not found")
		return store.CronJob{}, store.Server{}, false
	}
	account := accountID(r)
	job, err := a.store.GetCronJob(r.Context(), account, id)
	if isNotFound(err) {
		writeError(w, http.StatusNotFound, "cron job not found")
		return job, store.Server{}, false
	} else if err != nil {
		internalError(w, err)
		return job, store.Server{}, false
	}
	// Root's cron is the server's, not a site's.
	if job.SiteID == nil && !a.allow(w, r, capServer) {
		return job, store.Server{}, false
	}
	sv, err := a.store.GetServer(r.Context(), account, job.ServerID)
	if err != nil {
		internalError(w, err)
		return job, sv, false
	}
	return job, sv, true
}

// cronFileChanges reports whether a change to a job alters what is on the
// server: root's file is absent while root tools are off.
func cronFileChanges(ctx context.Context, c store.CronTx, siteID *int64, wasEnabled, isEnabled bool) (bool, error) {
	if !wasEnabled && !isEnabled {
		return false, nil
	}
	if siteID != nil {
		return true, nil
	}
	return c.RootTools(ctx)
}

func (a *API) handleUpdateCron(w http.ResponseWriter, r *http.Request) {
	job, sv, ok := a.cronFromPath(w, r)
	if !ok {
		return
	}
	var in cronInput
	if !readJSON(w, r, &in) {
		return
	}
	if err := in.validate(); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	enabled := in.Enabled == nil || *in.Enabled
	account := accountID(r)
	err := a.store.WithCronLock(r.Context(), sv.ID, func(c store.CronTx) error {
		if err := c.Update(r.Context(), job.ID, in.Schedule, in.Command, in.Description, enabled); err != nil {
			return err
		}
		sync, err := cronFileChanges(r.Context(), c, job.SiteID, job.Enabled, enabled)
		if err != nil || !sync {
			return err
		}
		return a.syncCron(r.Context(), c, account, sv.ID, job.SiteID, "update", job.ID)
	})
	if err != nil {
		writeAPIError(w, err)
		return
	}
	job, err = a.store.GetCronJob(r.Context(), account, job.ID)
	if err != nil {
		internalError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, job)
}

func (a *API) handleDeleteCron(w http.ResponseWriter, r *http.Request) {
	job, sv, ok := a.cronFromPath(w, r)
	if !ok {
		return
	}
	account := accountID(r)
	err := a.store.WithCronLock(r.Context(), sv.ID, func(c store.CronTx) error {
		if err := c.Delete(r.Context(), job.ID); err != nil {
			return err
		}
		sync, err := cronFileChanges(r.Context(), c, job.SiteID, job.Enabled, false)
		if err != nil || !sync {
			return err
		}
		return a.syncCron(r.Context(), c, account, sv.ID, job.SiteID, "delete", job.ID)
	})
	if err != nil {
		writeAPIError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleRunCron runs a cron job's command once now, as a queued job whose
// output shows in the job log.
func (a *API) handleRunCron(w http.ResponseWriter, r *http.Request) {
	job, sv, ok := a.cronFromPath(w, r)
	if !ok {
		return
	}
	if job.SiteID == nil && !sv.RootTools {
		writeError(w, http.StatusForbidden, "root cron jobs need root tools; turn them on in the server's Overview")
		return
	}
	account := accountID(r)
	site, err := a.cronSite(r.Context(), account, job.SiteID)
	if err != nil {
		internalError(w, err)
		return
	}
	ref := store.JobRef{}
	if job.SiteID != nil {
		ref = store.SiteRef(*job.SiteID)
	}
	queued, err := a.jobs.Enqueue(r.Context(), account, sv.ID, ref, protocol.ActionCronRun, protocol.CronRun{Site: site, Command: job.Command})
	if err != nil {
		internalError(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, queued)
}

// handleSetRootTools turns a server's root tools on (after the server's name
// is typed) or off. Root's cron file follows: written when they go on,
// removed when they go off, so the change needs the server online when root
// cron jobs exist. The root jobs stay in the panel, paused, while off.
func (a *API) handleSetRootTools(w http.ResponseWriter, r *http.Request) {
	sv, ok := a.serverFromPath(w, r)
	if !ok {
		return
	}
	var in struct {
		Enabled bool   `json:"enabled"`
		Confirm string `json:"confirm"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	if in.Enabled && in.Confirm != sv.Name {
		writeError(w, http.StatusBadRequest, "type the server's name to turn on root tools")
		return
	}
	account := accountID(r)
	changed := false
	err := a.store.WithCronLock(r.Context(), sv.ID, func(c store.CronTx) error {
		on, err := c.RootTools(r.Context())
		if err != nil || on == in.Enabled {
			return err
		}
		if err := c.SetRootTools(r.Context(), in.Enabled); err != nil {
			return err
		}
		changed = true
		jobs, err := c.Enabled(r.Context(), nil)
		if err != nil || len(jobs) == 0 {
			return err
		}
		change := "root tools off"
		if in.Enabled {
			change = "root tools on"
		}
		return a.syncCron(r.Context(), c, account, sv.ID, nil, change, 0)
	})
	if err != nil {
		writeAPIError(w, err)
		return
	}
	if changed {
		if err := a.store.RecordJob(r.Context(), account, sv.ID, store.JobRef{}, "server.root_tools", mustJSON(map[string]bool{"enabled": in.Enabled}), true, ""); err != nil {
			log.Printf("recording root tools change on server %d: %v", sv.ID, err)
		}
	}
	sv.RootTools = in.Enabled
	writeJSON(w, http.StatusOK, a.view(sv))
}

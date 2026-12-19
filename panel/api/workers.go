package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/arman-arif/control-portal/panel/store"
	"github.com/arman-arif/control-portal/protocol"
)

// Workers live in the panel and are written to the server whole, one
// Supervisor file per site, each time they change. As with cron, a change
// is committed only once the agent has applied it.

type workerInput struct {
	// Kind is read on create only: "app" makes the site's web process.
	Kind      string `json:"kind"`
	Name      string `json:"name"`
	Command   string `json:"command"`
	Directory string `json:"directory"`
	Processes int    `json:"processes"`
	StopWait  int    `json:"stop_wait"`
	Enabled   *bool  `json:"enabled"`
}

func (in *workerInput) validate(kind string) error {
	in.Name = strings.TrimSpace(in.Name)
	if kind == store.WorkerApp {
		if in.Processes > 1 {
			return errors.New("an app is one process: it has one port to listen on")
		}
		if in.Name == "" {
			in.Name = "App"
		}
	}
	in.Directory = strings.Trim(strings.TrimSpace(in.Directory), "/")
	if in.Processes == 0 {
		in.Processes = 1
	}
	if in.StopWait == 0 {
		in.StopWait = 10
	}
	if in.Name == "" || utf8.RuneCountInString(in.Name) > 60 || strings.ContainsAny(in.Name, "\r\n\t") {
		return errors.New("give the worker a name of up to 60 characters")
	}
	return protocol.Worker{ID: 1, Command: in.Command, Directory: in.Directory, Processes: in.Processes, StopWait: in.StopWait}.Validate()
}

func (in workerInput) worker(id int64) store.Worker {
	return store.Worker{ID: id, Kind: in.Kind, Name: in.Name, Command: in.Command, Directory: in.Directory, Processes: in.Processes,
		StopWait: in.StopWait, Enabled: in.Enabled == nil || *in.Enabled}
}

// workerSite checks that a site can have its workers changed now, and
// returns its server.
func (a *API) workerSite(ctx context.Context, site store.Site) error {
	if site.Status == store.SiteDeleting {
		return &apiError{http.StatusConflict, "this site is being deleted"}
	}
	if inv, ok := a.hub.Inventory(site.ServerID); ok && inv.Supervisor == "" {
		return &apiError{http.StatusConflict, "Supervisor is not installed; install it from the server's Stack tab"}
	}
	return nil
}

// syncWorkers writes the site's enabled workers to the server and records
// the change in the site's job history, by name and never by command.
func (a *API) syncWorkers(ctx context.Context, c store.WorkerTx, site store.Site, change, name string) error {
	workers, err := c.Enabled(ctx)
	if err != nil {
		return err
	}
	p := protocol.WorkerSync{Site: a.siteParams(site), Workers: make([]protocol.Worker, len(workers))}
	for i, w := range workers {
		p.Workers[i] = protocol.Worker{ID: w.ID, Command: w.Command, Directory: w.Directory, Processes: w.Processes, StopWait: w.StopWait,
			App: w.Kind == store.WorkerApp}
	}
	if err := p.Validate(); err != nil {
		return &apiError{http.StatusBadRequest, err.Error()}
	}
	res, err := a.runToolJob(ctx, site.ServerID, protocol.Job{Action: protocol.ActionWorkerSync, Params: mustJSON(p)})
	var ae *apiError
	if err == nil || errors.As(err, &ae) && ae.status == http.StatusUnprocessableEntity {
		params := mustJSON(map[string]any{"change": change, "worker": name, "workers": len(workers)})
		if rerr := a.store.RecordJob(ctx, site.UserID, site.ServerID, store.SiteRef(site.ID), protocol.ActionWorkerSync, params, res.OK, res.Error); rerr != nil {
			log.Printf("recording a worker change on site %d: %v", site.ID, rerr)
		}
	}
	return err
}

type workerView struct {
	store.Worker
	// Processes Supervisor reports for the worker; empty when it isn't
	// enabled or the server didn't answer.
	Status []protocol.WorkerProcess `json:"status"`
}

func (a *API) handleListWorkers(w http.ResponseWriter, r *http.Request) {
	site, ok := a.siteFromPath(w, r)
	if !ok {
		return
	}
	workers, err := a.store.ListWorkers(r.Context(), accountID(r), site.ID)
	if err != nil {
		internalError(w, err)
		return
	}
	inv, hasInv := a.hub.Inventory(site.ServerID)
	out := map[string]any{"supervisor": !hasInv || inv.Supervisor != "", "status_error": ""}
	views := make([]workerView, len(workers))
	for i, wk := range workers {
		views[i] = workerView{Worker: wk, Status: []protocol.WorkerProcess{}}
	}
	if len(workers) > 0 && a.hub.Online(site.ServerID) && (!hasInv || inv.Supervisor != "") {
		res, err := a.runToolJob(r.Context(), site.ServerID, protocol.Job{Action: protocol.ActionWorkerStatus})
		var procs []protocol.WorkerProcess
		if err != nil {
			out["status_error"] = err.Error()
		} else if json.Unmarshal(res.Result, &procs) == nil {
			for i := range views {
				for _, p := range procs {
					if p.SystemUser == site.SystemUser && p.ID == views[i].ID {
						views[i].Status = append(views[i].Status, p)
					}
				}
			}
		}
	} else if len(workers) > 0 && !a.hub.Online(site.ServerID) {
		out["status_error"] = "the server is offline"
	}
	out["workers"] = views
	writeJSON(w, http.StatusOK, out)
}

func (a *API) handleCreateWorker(w http.ResponseWriter, r *http.Request) {
	site, ok := a.siteFromPath(w, r)
	if !ok {
		return
	}
	var in workerInput
	if !readJSON(w, r, &in) {
		return
	}
	switch in.Kind {
	case "":
		in.Kind = store.WorkerPlain
	case store.WorkerPlain:
	case store.WorkerApp:
		if !protocol.IsAppType(site.Type) {
			writeError(w, http.StatusBadRequest, "only a Node.js or Python site has an app process")
			return
		}
	default:
		writeError(w, http.StatusBadRequest, "kind is worker or app")
		return
	}
	if err := in.validate(in.Kind); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	ctx := r.Context()
	if err := a.workerSite(ctx, site); err != nil {
		writeAPIError(w, err)
		return
	}
	var made store.Worker
	err := a.store.WithWorkerLock(ctx, site.ID, func(c store.WorkerTx) error {
		if n, err := c.Count(ctx); err != nil {
			return err
		} else if n >= protocol.MaxWorkers {
			return &apiError{http.StatusConflict, fmt.Sprintf("a site can have at most %d workers", protocol.MaxWorkers)}
		}
		var err error
		if made, err = c.Create(ctx, accountID(r), site.ServerID, in.worker(0)); errors.Is(err, store.ErrAppExists) {
			return &apiError{http.StatusConflict, "this site already has its app process; edit that one"}
		} else if err != nil {
			return err
		}
		if !made.Enabled {
			return nil
		}
		return a.syncWorkers(ctx, c, site, "create", made.Name)
	})
	if err != nil {
		writeAPIError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, made)
}

// workerFromPath loads the worker named by {id} and its site.
func (a *API) workerFromPath(w http.ResponseWriter, r *http.Request) (store.Worker, store.Site, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusNotFound, "worker not found")
		return store.Worker{}, store.Site{}, false
	}
	wk, err := a.store.GetWorker(r.Context(), accountID(r), id)
	if isNotFound(err) {
		writeError(w, http.StatusNotFound, "worker not found")
		return wk, store.Site{}, false
	} else if err != nil {
		internalError(w, err)
		return wk, store.Site{}, false
	}
	site, err := a.store.GetSite(r.Context(), accountID(r), wk.SiteID)
	if err != nil {
		internalError(w, err)
		return wk, site, false
	}
	return wk, site, true
}

func (a *API) handleUpdateWorker(w http.ResponseWriter, r *http.Request) {
	wk, site, ok := a.workerFromPath(w, r)
	if !ok {
		return
	}
	var in workerInput
	if !readJSON(w, r, &in) {
		return
	}
	if err := in.validate(wk.Kind); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	ctx := r.Context()
	if err := a.workerSite(ctx, site); err != nil {
		writeAPIError(w, err)
		return
	}
	next := in.worker(wk.ID)
	change := "update"
	if wk.Enabled && !next.Enabled {
		change = "stop"
	} else if !wk.Enabled && next.Enabled {
		change = "start"
	}
	var saved store.Worker
	err := a.store.WithWorkerLock(ctx, site.ID, func(c store.WorkerTx) error {
		var err error
		if saved, err = c.Update(ctx, next); err != nil {
			return err
		}
		if !wk.Enabled && !next.Enabled {
			return nil // not on the server either way
		}
		return a.syncWorkers(ctx, c, site, change, saved.Name)
	})
	if isNotFound(err) {
		writeError(w, http.StatusNotFound, "worker not found")
		return
	} else if err != nil {
		writeAPIError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, saved)
}

func (a *API) handleDeleteWorker(w http.ResponseWriter, r *http.Request) {
	wk, site, ok := a.workerFromPath(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	err := a.store.WithWorkerLock(ctx, site.ID, func(c store.WorkerTx) error {
		if err := c.Delete(ctx, wk.ID); err != nil {
			return err
		}
		if !wk.Enabled {
			return nil
		}
		return a.syncWorkers(ctx, c, site, "delete", wk.Name)
	})
	if err != nil {
		writeAPIError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *API) handleRestartWorker(w http.ResponseWriter, r *http.Request) {
	wk, site, ok := a.workerFromPath(w, r)
	if !ok {
		return
	}
	if !wk.Enabled {
		writeError(w, http.StatusConflict, "this worker is stopped; start it instead")
		return
	}
	ref := protocol.WorkerRef{Site: a.siteParams(site), ID: wk.ID}
	res, err := a.runToolJob(r.Context(), site.ServerID, protocol.Job{Action: protocol.ActionWorkerRestart, Params: mustJSON(ref)})
	var ae *apiError
	if err == nil || errors.As(err, &ae) && ae.status == http.StatusUnprocessableEntity {
		params := mustJSON(map[string]any{"worker": wk.Name})
		if rerr := a.store.RecordJob(r.Context(), site.UserID, site.ServerID, store.SiteRef(site.ID), protocol.ActionWorkerRestart, params, res.OK, res.Error); rerr != nil {
			log.Printf("recording a worker restart on site %d: %v", site.ID, rerr)
		}
	}
	if err != nil {
		writeAPIError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *API) handleWorkerLog(w http.ResponseWriter, r *http.Request) {
	wk, site, ok := a.workerFromPath(w, r)
	if !ok {
		return
	}
	process, _ := strconv.Atoi(r.URL.Query().Get("process"))
	if process < 0 || process >= wk.Processes {
		writeError(w, http.StatusBadRequest, "this worker has no such process")
		return
	}
	ref := protocol.WorkerRef{Site: a.siteParams(site), ID: wk.ID, Process: process}
	res, err := a.runToolJob(r.Context(), site.ServerID, protocol.Job{Action: protocol.ActionWorkerLog, Params: mustJSON(ref)})
	if err != nil {
		writeAPIError(w, err)
		return
	}
	var out protocol.WorkerLog
	if err := json.Unmarshal(res.Result, &out); err != nil {
		writeError(w, http.StatusBadGateway, "the server sent a log Keel couldn't read")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, out)
}

package api

import (
	"encoding/json"
	"errors"
	"log"
	"net/http"

	"github.com/arman-arif/control-portal/panel/store"
	"github.com/arman-arif/control-portal/protocol"
)

// The firewall's state lives only on the server: these handlers ask the
// agent each time, and record changes in the server's job history.

func (a *API) firewallServer(w http.ResponseWriter, r *http.Request) (store.Server, bool) {
	sv, ok := a.serverFromPath(w, r)
	if ok && !sv.Linked {
		writeError(w, http.StatusConflict, "this server is not linked yet")
		return sv, false
	}
	return sv, ok
}

func writeFirewallStatus(w http.ResponseWriter, res protocol.JobResult) {
	var st protocol.FirewallStatus
	if err := json.Unmarshal(res.Result, &st); err != nil {
		internalError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (a *API) handleGetFirewall(w http.ResponseWriter, r *http.Request) {
	sv, ok := a.firewallServer(w, r)
	if !ok {
		return
	}
	res, err := a.runToolJob(r.Context(), sv.ID, protocol.Job{Action: protocol.ActionFirewallStatus})
	if err != nil {
		writeAPIError(w, err)
		return
	}
	writeFirewallStatus(w, res)
}

func (a *API) handleChangeFirewall(w http.ResponseWriter, r *http.Request) {
	sv, ok := a.firewallServer(w, r)
	if !ok {
		return
	}
	var c protocol.FirewallChange
	if !readJSON(w, r, &c) {
		return
	}
	if err := c.Validate(); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	res, err := a.runToolJob(r.Context(), sv.ID, protocol.Job{Action: protocol.ActionFirewallChange, Params: mustJSON(c)})
	var ae *apiError
	if err == nil || errors.As(err, &ae) && ae.status == http.StatusUnprocessableEntity {
		if rerr := a.store.RecordJob(r.Context(), userFrom(r).ID, sv.ID, store.JobRef{}, protocol.ActionFirewallChange, mustJSON(c), res.OK, res.Error); rerr != nil {
			log.Printf("recording firewall change on server %d: %v", sv.ID, rerr)
		}
	}
	if err != nil {
		writeAPIError(w, err)
		return
	}
	writeFirewallStatus(w, res)
}

func (a *API) handleInstallFirewall(w http.ResponseWriter, r *http.Request) {
	sv, ok := a.firewallServer(w, r)
	if !ok {
		return
	}
	a.enqueue(w, r, sv.ID, protocol.ActionFirewallInstall, nil)
}

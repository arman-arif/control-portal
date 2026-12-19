package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"

	"github.com/arman-arif/control-portal/panel/store"
	"github.com/arman-arif/control-portal/protocol"
)

// Server users and their SSH keys live on the server; the panel asks the
// agent each time. A site's user can always be managed; anyone else (root,
// users Keel didn't make, new users, sudo) needs root tools.

type serverUserView struct {
	protocol.ServerUser
	Site       string `json:"site"`       // domain of the site the user belongs to
	Keel       bool   `json:"keel"`       // created by Keel: can be deleted, sudo can change
	Manageable bool   `json:"manageable"` // keys can change now
}

type usersView struct {
	RootTools bool             `json:"root_tools"`
	Users     []serverUserView `json:"users"`
}

// siteUsers maps the system users of the server's sites to their domains.
func (a *API) siteUsers(ctx context.Context, userID, serverID int64) (map[string]string, error) {
	sites, err := a.store.ListSites(ctx, userID, serverID)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, s := range sites {
		out[s.SystemUser] = s.Domain
	}
	return out, nil
}

func (a *API) writeUsers(w http.ResponseWriter, r *http.Request, sv store.Server, res protocol.JobResult) {
	var list protocol.UsersList
	if err := json.Unmarshal(res.Result, &list); err != nil {
		internalError(w, err)
		return
	}
	user := userFrom(r)
	sites, err := a.siteUsers(r.Context(), user.ID, sv.ID)
	if err != nil {
		internalError(w, err)
		return
	}
	keel, err := a.store.KeelUsers(r.Context(), user.ID, sv.ID)
	if err != nil {
		internalError(w, err)
		return
	}
	out := usersView{RootTools: sv.RootTools, Users: []serverUserView{}}
	for _, u := range list.Users {
		v := serverUserView{ServerUser: u, Site: sites[u.Name], Keel: keel[u.Name]}
		v.Manageable = v.Site != "" || sv.RootTools
		out.Users = append(out.Users, v)
	}
	writeJSON(w, http.StatusOK, out)
}

// userAccess checks that the current user may change a server user: its
// site's domain if it is a site user, and whether Keel made it.
func (a *API) userAccess(ctx context.Context, userID int64, sv store.Server, name string, needKeel bool) (site string, err error) {
	sites, err := a.siteUsers(ctx, userID, sv.ID)
	if err != nil {
		return "", err
	}
	site = sites[name]
	if needKeel {
		keel, err := a.store.KeelUsers(ctx, userID, sv.ID)
		if err != nil {
			return "", err
		}
		if !keel[name] {
			return "", &apiError{http.StatusForbidden, fmt.Sprintf("%s wasn't created by Keel, so Keel won't delete it or change its sudo", name)}
		}
	}
	if (site == "" || needKeel) && !sv.RootTools {
		return "", &apiError{http.StatusForbidden, fmt.Sprintf("managing %s needs root tools; turn them on in the server's Overview", name)}
	}
	return site, nil
}

// changeUsers sends a user change to the agent, records it and answers
// with the users afterwards.
func (a *API) changeUsers(w http.ResponseWriter, r *http.Request, sv store.Server, action string, params any, history map[string]any) (bool, error) {
	res, err := a.runToolJob(r.Context(), sv.ID, protocol.Job{Action: action, Params: mustJSON(params)})
	var ae *apiError
	if err == nil || errors.As(err, &ae) && ae.status == http.StatusUnprocessableEntity {
		if rerr := a.store.RecordJob(r.Context(), userFrom(r).ID, sv.ID, store.JobRef{}, action, mustJSON(history), res.OK, res.Error); rerr != nil {
			log.Printf("recording %s on server %d: %v", action, sv.ID, rerr)
		}
	}
	if err != nil {
		return false, err
	}
	a.writeUsers(w, r, sv, res)
	return true, nil
}

func (a *API) handleListServerUsers(w http.ResponseWriter, r *http.Request) {
	sv, ok := a.linkedServer(w, r)
	if !ok {
		return
	}
	res, err := a.runToolJob(r.Context(), sv.ID, protocol.Job{Action: protocol.ActionUsersList})
	if err != nil {
		writeAPIError(w, err)
		return
	}
	a.writeUsers(w, r, sv, res)
}

func (a *API) handleCreateServerUser(w http.ResponseWriter, r *http.Request) {
	sv, ok := a.linkedServer(w, r)
	if !ok {
		return
	}
	var in protocol.UserCreate
	if !readJSON(w, r, &in) {
		return
	}
	if err := protocol.ValidateNewUserName(in.Name); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if !sv.RootTools {
		writeError(w, http.StatusForbidden, "creating users needs root tools; turn them on in the server's Overview")
		return
	}
	user := userFrom(r)
	if keel, err := a.store.KeelUsers(r.Context(), user.ID, sv.ID); err != nil {
		internalError(w, err)
		return
	} else if keel[in.Name] {
		writeError(w, http.StatusConflict, "Keel already made a user "+in.Name+" on this server")
		return
	}
	// Recorded first, so a user made just as the answer is lost can still
	// be deleted; a failed create removes the row again.
	if err := a.store.AddKeelUser(r.Context(), user.ID, sv.ID, in.Name); err != nil {
		internalError(w, err)
		return
	}
	done, err := a.changeUsers(w, r, sv, protocol.ActionUserCreate, in, map[string]any{"name": in.Name, "sudo": in.Sudo})
	if !done {
		var ae *apiError
		if errors.As(err, &ae) && ae.status == http.StatusUnprocessableEntity {
			if derr := a.store.DeleteKeelUser(r.Context(), sv.ID, in.Name); derr != nil {
				log.Printf("forgetting user %s on server %d: %v", in.Name, sv.ID, derr)
			}
		}
		writeAPIError(w, err)
	}
}

func (a *API) handleDeleteServerUser(w http.ResponseWriter, r *http.Request) {
	sv, ok := a.linkedServer(w, r)
	if !ok {
		return
	}
	name := r.PathValue("name")
	if err := protocol.ValidateUserName(name); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if _, err := a.userAccess(r.Context(), userFrom(r).ID, sv, name, true); err != nil {
		writeAPIError(w, err)
		return
	}
	done, err := a.changeUsers(w, r, sv, protocol.ActionUserDelete, protocol.UserName{Name: name}, map[string]any{"name": name})
	if !done {
		writeAPIError(w, err)
		return
	}
	if err := a.store.DeleteKeelUser(r.Context(), sv.ID, name); err != nil {
		log.Printf("forgetting user %s on server %d: %v", name, sv.ID, err)
	}
}

func (a *API) handleSetServerUserSudo(w http.ResponseWriter, r *http.Request) {
	sv, ok := a.linkedServer(w, r)
	if !ok {
		return
	}
	name := r.PathValue("name")
	var in struct {
		Sudo bool `json:"sudo"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	if err := protocol.ValidateUserName(name); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if _, err := a.userAccess(r.Context(), userFrom(r).ID, sv, name, true); err != nil {
		writeAPIError(w, err)
		return
	}
	if done, err := a.changeUsers(w, r, sv, protocol.ActionUserSudo, protocol.UserSudo{Name: name, Sudo: in.Sudo}, map[string]any{"name": name, "sudo": in.Sudo}); !done {
		writeAPIError(w, err)
	}
}

func (a *API) handleAddSSHKey(w http.ResponseWriter, r *http.Request) {
	sv, ok := a.linkedServer(w, r)
	if !ok {
		return
	}
	var in struct {
		Key string `json:"key"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	p := protocol.SSHKeyAdd{User: r.PathValue("name"), Key: in.Key}
	if err := p.Validate(); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	site, err := a.userAccess(r.Context(), userFrom(r).ID, sv, p.User, false)
	if err != nil {
		writeAPIError(w, err)
		return
	}
	// A site user is made without a login shell; its first key gives it one.
	p.LoginShell = site != ""
	_, key, _ := protocol.ParseSSHKey(p.Key)
	if done, err := a.changeUsers(w, r, sv, protocol.ActionSSHKeyAdd, p,
		map[string]any{"user": p.User, "fingerprint": key.Fingerprint, "type": key.Type, "comment": key.Comment}); !done {
		writeAPIError(w, err)
	}
}

func (a *API) handleRemoveSSHKey(w http.ResponseWriter, r *http.Request) {
	sv, ok := a.linkedServer(w, r)
	if !ok {
		return
	}
	p := protocol.SSHKeyRemove{User: r.PathValue("name"), Fingerprint: r.URL.Query().Get("fingerprint")}
	if err := p.Validate(); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	site, err := a.userAccess(r.Context(), userFrom(r).ID, sv, p.User, false)
	if err != nil {
		writeAPIError(w, err)
		return
	}
	p.NoLoginShell = site != ""
	if done, err := a.changeUsers(w, r, sv, protocol.ActionSSHKeyRemove, p, map[string]any{"user": p.User, "fingerprint": p.Fingerprint}); !done {
		writeAPIError(w, err)
	}
}

package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/arman-arif/control-portal/panel/store"
	"golang.org/x/crypto/bcrypt"
)

// Teams: the owner invites people by email; an invite is a link, good for
// inviteTTL, that makes the person's own login on the team.

const inviteTTL = 7 * 24 * time.Hour

// me is the logged in person, with the team they are on if it isn't their
// own.
func (a *API) me(r *http.Request) any {
	u := userFrom(r)
	out := struct {
		store.User
		Team string `json:"team,omitempty"`
	}{User: u}
	if u.AccountID != u.ID {
		if owner, err := a.store.UserEmail(r.Context(), u.AccountID); err == nil {
			out.Team = owner
		}
	}
	return out
}

func (a *API) handleGetTeam(w http.ResponseWriter, r *http.Request) {
	members, err := a.store.TeamMembers(r.Context(), accountID(r))
	if err != nil {
		internalError(w, err)
		return
	}
	invites := []store.Invite{}
	if roleCaps[userFrom(r).Role] >= capTeam {
		if invites, err = a.store.ListInvites(r.Context(), accountID(r)); err != nil {
			internalError(w, err)
			return
		}
	}
	require, err := a.store.RequireTwoFactor(r.Context(), accountID(r))
	if err != nil {
		internalError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"members": members, "invites": invites, "roles": memberRoles, "require_2fa": require})
}

func (a *API) handleTeamSettings(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Require2FA bool `json:"require_2fa"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	if err := a.store.SetRequireTwoFactor(r.Context(), accountID(r), in.Require2FA); errors.Is(err, store.ErrNoTwoFactor) {
		writeError(w, http.StatusConflict, "turn on two-factor login for yourself first (Settings, Security)")
		return
	} else if err != nil {
		internalError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *API) inviteLink(token string) string {
	return a.cfg.PublicURL + "/invite/" + token
}

func (a *API) handleCreateInvite(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Email string `json:"email"`
		Role  string `json:"role"`
		// ServerIDs limits the person to these servers; null is all.
		ServerIDs []int64 `json:"server_ids"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	email, err := normalizeEmail(in.Email)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if !slices.Contains(memberRoles, in.Role) {
		writeError(w, http.StatusBadRequest, "choose a role: admin, developer or viewer")
		return
	}
	if in.Role == "admin" && in.ServerIDs != nil {
		writeError(w, http.StatusBadRequest, "admins have all servers; choose developer or viewer to limit them")
		return
	}
	if _, _, err := a.store.UserByEmail(r.Context(), email); err == nil {
		writeError(w, http.StatusConflict, "this address already has a Keel login; a person can be on one team")
		return
	} else if !isNotFound(err) {
		internalError(w, err)
		return
	}
	tok := newToken()
	u := userFrom(r)
	inv, err := a.store.CreateInvite(r.Context(), accountID(r), email, in.Role, in.ServerIDs, hashToken(tok), u.ID, time.Now().Add(inviteTTL))
	if err != nil {
		internalError(w, err)
		return
	}
	link := a.inviteLink(tok)
	body := fmt.Sprintf(`%s invited you to their Keel panel as %s.

Open this link to set your password and join (it works for 7 days, once):

%s

If you didn't expect this, ignore this email.
`, u.Email, in.Role, link)
	emailed, mailError := true, ""
	if err := a.mailTo(r.Context(), accountID(r), email, "You're invited to Keel", body); err != nil {
		emailed = false
		if !errors.Is(err, errNoMail) {
			mailError = err.Error()
			log.Printf("emailing an invite: %v", err)
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusCreated, map[string]any{"invite": inv, "link": link, "emailed": emailed, "mail_error": mailError})
}

func pathInt(r *http.Request, name string) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue(name), 10, 64)
	return id, err == nil
}

func (a *API) handleDeleteInvite(w http.ResponseWriter, r *http.Request) {
	id, ok := pathInt(r, "id")
	if !ok {
		writeError(w, http.StatusNotFound, "invite not found")
		return
	}
	if err := a.store.DeleteInvite(r.Context(), accountID(r), id); isNotFound(err) {
		writeError(w, http.StatusNotFound, "invite not found")
		return
	} else if err != nil {
		internalError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *API) handleSetMemberRole(w http.ResponseWriter, r *http.Request) {
	id, ok := pathInt(r, "id")
	if !ok {
		writeError(w, http.StatusNotFound, "member not found")
		return
	}
	// Either or both: a new role, and the servers (null in "server_ids"
	// lifts the limit).
	var in struct {
		Role      *string         `json:"role"`
		ServerIDs json.RawMessage `json:"server_ids"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	if in.Role == nil && in.ServerIDs == nil {
		writeError(w, http.StatusBadRequest, "give a role or server_ids")
		return
	}
	if in.Role != nil {
		if !slices.Contains(memberRoles, *in.Role) {
			writeError(w, http.StatusBadRequest, "choose a role: admin, developer or viewer")
			return
		}
		if err := a.store.SetMemberRole(r.Context(), accountID(r), id, *in.Role); isNotFound(err) {
			writeError(w, http.StatusNotFound, "member not found")
			return
		} else if err != nil {
			internalError(w, err)
			return
		}
	}
	if in.ServerIDs != nil {
		var ids []int64 // stays nil for JSON null
		if err := json.Unmarshal(in.ServerIDs, &ids); err != nil {
			writeError(w, http.StatusBadRequest, "server_ids is a list of server ids, or null for all servers")
			return
		}
		err := a.store.SetMemberServers(r.Context(), accountID(r), id, ids)
		switch {
		case isNotFound(err):
			writeError(w, http.StatusNotFound, "member not found")
			return
		case errors.Is(err, store.ErrAdminAllServers):
			writeError(w, http.StatusBadRequest, "admins have all servers; make them a developer or viewer to limit them")
			return
		case err != nil:
			internalError(w, err)
			return
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *API) handleRemoveMember(w http.ResponseWriter, r *http.Request) {
	id, ok := pathInt(r, "id")
	if !ok {
		writeError(w, http.StatusNotFound, "member not found")
		return
	}
	if err := a.store.RemoveMember(r.Context(), accountID(r), id); isNotFound(err) {
		writeError(w, http.StatusNotFound, "member not found")
		return
	} else if err != nil {
		internalError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleGetInvite shows an invite to the person who has its link.
func (a *API) handleGetInvite(w http.ResponseWriter, r *http.Request) {
	inv, err := a.store.InviteByToken(r.Context(), hashToken(r.URL.Query().Get("token")))
	if isNotFound(err) {
		writeError(w, http.StatusNotFound, "this invite expired or was already used; ask for a new one")
		return
	} else if err != nil {
		internalError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, inv)
}

// handleAcceptInvite makes the invited person's login and logs them in.
func (a *API) handleAcceptInvite(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Token    string `json:"token"`
		Password string `json:"password"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	if len(in.Password) < 8 || len(in.Password) > 72 {
		writeError(w, http.StatusBadRequest, "the password must be 8 to 72 characters")
		return
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(in.Password), bcrypt.DefaultCost)
	if err != nil {
		internalError(w, err)
		return
	}
	u, err := a.store.AcceptInvite(r.Context(), hashToken(in.Token), string(hash))
	switch {
	case isNotFound(err):
		writeError(w, http.StatusNotFound, "this invite expired or was already used; ask for a new one")
		return
	case errors.Is(err, store.ErrEmailTaken):
		writeError(w, http.StatusConflict, "this address already has a Keel login")
		return
	case err != nil:
		internalError(w, err)
		return
	}
	setAuditActor(r, u, "team.joined")
	if err := a.startSession(w, r, u.ID); err != nil {
		internalError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, u)
}

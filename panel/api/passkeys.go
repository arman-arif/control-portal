package api

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"log"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/arman-arif/control-portal/panel/store"
	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"
)

// Passkeys are a second factor, like an authenticator app. The relying
// party is the host of KEEL_PUBLIC_URL, so browsers only offer them on
// that address.

// webAuthn sets up the relying party, or says why passkeys can't work at
// the panel's address.
func (a *API) webAuthn() (*webauthn.WebAuthn, error) {
	u, err := url.Parse(a.cfg.PublicURL)
	if err != nil || u.Host == "" {
		return nil, errors.New("passkeys need KEEL_PUBLIC_URL to be set")
	}
	host := u.Hostname()
	if net.ParseIP(host) != nil {
		return nil, errors.New("passkeys need the panel to be reached by a domain name, not an IP address")
	}
	if u.Scheme != "https" && host != "localhost" && !strings.HasSuffix(host, ".localhost") {
		return nil, errors.New("passkeys need the panel on HTTPS")
	}
	return webauthn.New(&webauthn.Config{
		RPID:          host,
		RPDisplayName: "Keel",
		RPOrigins:     []string{u.Scheme + "://" + u.Host},
	})
}

// passkeyUser is a user as the WebAuthn library sees them.
type passkeyUser struct {
	id    []byte
	email string
	creds []webauthn.Credential
}

func (p *passkeyUser) WebAuthnID() []byte                         { return p.id }
func (p *passkeyUser) WebAuthnName() string                       { return p.email }
func (p *passkeyUser) WebAuthnDisplayName() string                { return p.email }
func (p *passkeyUser) WebAuthnCredentials() []webauthn.Credential { return p.creds }

func (p *passkeyUser) descriptors() []protocol.CredentialDescriptor {
	d := make([]protocol.CredentialDescriptor, len(p.creds))
	for i, c := range p.creds {
		d[i] = c.Descriptor()
	}
	return d
}

func (a *API) passkeyUser(ctx context.Context, u store.User) (*passkeyUser, error) {
	fresh := make([]byte, 64)
	rand.Read(fresh)
	id, err := a.store.WebAuthnID(ctx, u.ID, fresh)
	if err != nil {
		return nil, err
	}
	keys, err := a.store.Passkeys(ctx, u.ID)
	if err != nil {
		return nil, err
	}
	pu := &passkeyUser{id: id, email: u.Email}
	for _, k := range keys {
		var c webauthn.Credential
		if err := json.Unmarshal(k.Credential, &c); err != nil {
			return nil, err
		}
		pu.creds = append(pu.creds, c)
	}
	return pu, nil
}

// webAuthnError says why the library refused a passkey, for the person
// using it.
func webAuthnError(err error) string {
	var pe *protocol.Error
	if errors.As(err, &pe) && pe.Details != "" {
		return pe.Details
	}
	return err.Error()
}

// handleBeginPasskey starts adding a passkey: it returns the options for
// navigator.credentials.create.
func (a *API) handleBeginPasskey(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Password string `json:"password"`
	}
	if !readJSON(w, r, &in) || !a.checkPassword(w, r, in.Password) {
		return
	}
	wa, err := a.webAuthn()
	if err != nil {
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	pu, err := a.passkeyUser(r.Context(), userFrom(r))
	if err != nil {
		internalError(w, err)
		return
	}
	creation, session, err := wa.BeginRegistration(pu,
		webauthn.WithExclusions(pu.descriptors()),
		webauthn.WithResidentKeyRequirement(protocol.ResidentKeyRequirementPreferred))
	if err != nil {
		internalError(w, err)
		return
	}
	saved, _ := json.Marshal(session)
	if err := a.store.SetUserWebAuthnSession(r.Context(), userFrom(r).ID, saved); err != nil {
		internalError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, creation)
}

// passkeyName checks the name a user gives a passkey.
func passkeyName(s string) (string, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		s = "Passkey"
	}
	return s, utf8.RuneCountInString(s) <= 60 && !strings.ContainsAny(s, "\r\n\t")
}

// handleFinishPasskey checks the browser's new credential and saves it.
func (a *API) handleFinishPasskey(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name       string          `json:"name"`
		Credential json.RawMessage `json:"credential"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	name, ok := passkeyName(in.Name)
	if !ok {
		writeError(w, http.StatusBadRequest, "give the passkey a name of up to 60 characters")
		return
	}
	wa, err := a.webAuthn()
	if err != nil {
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	u := userFrom(r)
	saved, err := a.store.TakeUserWebAuthnSession(r.Context(), u.ID)
	if isNotFound(err) {
		writeError(w, http.StatusConflict, "start adding the passkey again")
		return
	} else if err != nil {
		internalError(w, err)
		return
	}
	var session webauthn.SessionData
	if err := json.Unmarshal(saved, &session); err != nil {
		internalError(w, err)
		return
	}
	pu, err := a.passkeyUser(r.Context(), u)
	if err != nil {
		internalError(w, err)
		return
	}
	parsed, err := protocol.ParseCredentialCreationResponseBytes(in.Credential)
	if err != nil {
		writeError(w, http.StatusUnprocessableEntity, "the browser's answer couldn't be read: "+webAuthnError(err))
		return
	}
	cred, err := wa.CreateCredential(pu, session, parsed)
	if err != nil {
		writeError(w, http.StatusUnprocessableEntity, "the passkey couldn't be checked: "+webAuthnError(err))
		return
	}
	credJSON, err := json.Marshal(cred)
	if err != nil {
		internalError(w, err)
		return
	}
	codes, hashes := newRecoveryCodes()
	made, err := a.store.AddPasskey(r.Context(), u.ID, name, cred.ID, credJSON, hashes)
	if errors.Is(err, store.ErrPasskeyAdded) {
		writeError(w, http.StatusConflict, "this passkey is already added")
		return
	} else if err != nil {
		internalError(w, err)
		return
	}
	writeRecoveryCodes(w, made, codes)
}

func (a *API) handleRenamePasskey(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusNotFound, "passkey not found")
		return
	}
	var in struct {
		Name string `json:"name"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	name, ok := passkeyName(in.Name)
	if !ok {
		writeError(w, http.StatusBadRequest, "give the passkey a name of up to 60 characters")
		return
	}
	if err := a.store.RenamePasskey(r.Context(), userFrom(r).ID, id, name); isNotFound(err) {
		writeError(w, http.StatusNotFound, "passkey not found")
		return
	} else if err != nil {
		internalError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *API) handleDeletePasskey(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusNotFound, "passkey not found")
		return
	}
	var in struct {
		Password string `json:"password"`
	}
	if !readJSON(w, r, &in) || !a.checkPassword(w, r, in.Password) {
		return
	}
	if err := a.store.DeletePasskey(r.Context(), userFrom(r).ID, id); isNotFound(err) {
		writeError(w, http.StatusNotFound, "passkey not found")
		return
	} else if err != nil {
		internalError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleBeginPasskeyLogin returns the options for navigator.credentials.get
// for the browser's pending login.
func (a *API) handleBeginPasskeyLogin(w http.ResponseWriter, r *http.Request) {
	c, err := r.Cookie(sessionCookie)
	if err != nil || c.Value == "" {
		writeError(w, http.StatusUnauthorized, "the login expired; log in again")
		return
	}
	pendingHash := hashToken(c.Value)
	u, err := a.store.PendingSessionUser(r.Context(), pendingHash)
	if isNotFound(err) {
		writeError(w, http.StatusUnauthorized, "the login expired; log in again")
		return
	} else if err != nil {
		internalError(w, err)
		return
	}
	wa, err := a.webAuthn()
	if err != nil {
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	pu, err := a.passkeyUser(r.Context(), u)
	if err != nil {
		internalError(w, err)
		return
	}
	if len(pu.creds) == 0 {
		writeError(w, http.StatusConflict, "no passkeys; use another method")
		return
	}
	assertion, session, err := wa.BeginLogin(pu)
	if err != nil {
		internalError(w, err)
		return
	}
	saved, _ := json.Marshal(session)
	if err := a.store.SetPendingWebAuthnSession(r.Context(), pendingHash, saved); isNotFound(err) {
		writeError(w, http.StatusUnauthorized, "the login expired; log in again")
		return
	} else if err != nil {
		internalError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, assertion)
}

// checkPasskeyLogin checks a passkey's answer to a login's challenge and
// saves its new sign count. A wrong answer is false, not an error.
func (a *API) checkPasskeyLogin(ctx context.Context, u store.User, saved, answer []byte) (bool, error) {
	wa, err := a.webAuthn()
	if err != nil {
		return false, nil
	}
	var session webauthn.SessionData
	if err := json.Unmarshal(saved, &session); err != nil {
		return false, err
	}
	pu, err := a.passkeyUser(ctx, u)
	if err != nil {
		return false, err
	}
	parsed, err := protocol.ParseCredentialRequestResponseBytes(answer)
	if err != nil {
		return false, nil
	}
	cred, err := wa.ValidateLogin(pu, session, parsed)
	if err != nil {
		return false, nil
	}
	if cred.Authenticator.CloneWarning {
		log.Printf("user %d: a passkey's sign count went back; it may have been copied, so the login was refused", u.ID)
		return false, nil
	}
	credJSON, err := json.Marshal(cred)
	if err != nil {
		return false, err
	}
	return true, a.store.PasskeyUsed(ctx, u.ID, cred.ID, credJSON)
}

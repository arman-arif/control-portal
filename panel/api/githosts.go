package api

import (
	"context"
	"encoding/hex"
	"errors"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/arman-arif/control-portal/panel/githost"
	"github.com/arman-arif/control-portal/panel/store"
	"github.com/arman-arif/control-portal/protocol"
)

// gitlab.com and Bitbucket connected by OAuth. The account registers its own
// OAuth application there and gives Keel its id and secret; after the
// approval, Keel can list the account's repositories and add a site's deploy
// key and webhook itself. Deploys still use the site's deploy key: the
// tokens are never sent to a server.

type gitHostView struct {
	Provider    string `json:"provider"`
	Configured  bool   `json:"configured"` // the OAuth application is saved
	Connected   bool   `json:"connected"`  // and approved
	ClientID    string `json:"client_id"`
	Username    string `json:"username"`
	CallbackURL string `json:"callback_url"` // to register with the provider
}

func (a *API) gitCallbackURL(provider string) string {
	return a.cfg.PublicURL + "/api/git-hosts/" + provider + "/callback"
}

func (a *API) gitApp(c store.GitConnection) (githost.App, error) {
	secret, err := a.cfg.Secrets.Open(c.ClientSecret)
	if err != nil {
		return githost.App{}, err
	}
	return githost.App{ClientID: c.ClientID, ClientSecret: string(secret), RedirectURI: a.gitCallbackURL(c.Provider)}, nil
}

// providerFromPath reads {provider}, answering 404 for one Keel doesn't know.
func providerFromPath(w http.ResponseWriter, r *http.Request) (string, bool) {
	p := r.PathValue("provider")
	if !githost.Valid(p) {
		writeError(w, http.StatusNotFound, "unknown git host")
		return "", false
	}
	return p, true
}

func (a *API) handleListGitHosts(w http.ResponseWriter, r *http.Request) {
	conns, err := a.store.ListGitConnections(r.Context(), accountID(r))
	if err != nil {
		internalError(w, err)
		return
	}
	out := []gitHostView{}
	for _, p := range []string{githost.GitLab, githost.Bitbucket} {
		v := gitHostView{Provider: p, CallbackURL: a.gitCallbackURL(p)}
		for _, c := range conns {
			if c.Provider == p {
				v.Configured, v.Connected, v.ClientID, v.Username = true, c.Connected(), c.ClientID, c.Username
			}
		}
		out = append(out, v)
	}
	writeJSON(w, http.StatusOK, out)
}

var oauthClientValue = regexp.MustCompile(`^[A-Za-z0-9._~-]{8,200}$`)

// handleSaveGitApp stores the OAuth application's id and secret.
func (a *API) handleSaveGitApp(w http.ResponseWriter, r *http.Request) {
	provider, ok := providerFromPath(w, r)
	if !ok {
		return
	}
	var in struct {
		ClientID     string `json:"client_id"`
		ClientSecret string `json:"client_secret"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	in.ClientID, in.ClientSecret = strings.TrimSpace(in.ClientID), strings.TrimSpace(in.ClientSecret)
	if !oauthClientValue.MatchString(in.ClientID) || !oauthClientValue.MatchString(in.ClientSecret) {
		writeError(w, http.StatusBadRequest, "paste the application's id and secret as the git host shows them")
		return
	}
	if err := a.store.SaveGitApp(r.Context(), accountID(r), provider, in.ClientID, a.cfg.Secrets.Seal([]byte(in.ClientSecret))); err != nil {
		internalError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *API) handleDeleteGitHost(w http.ResponseWriter, r *http.Request) {
	provider, ok := providerFromPath(w, r)
	if !ok {
		return
	}
	if err := a.store.DeleteGitConnection(r.Context(), accountID(r), provider); err != nil {
		internalError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleConnectGitHost starts the approval: it answers with the address on
// the git host to send the browser to.
func (a *API) handleConnectGitHost(w http.ResponseWriter, r *http.Request) {
	provider, ok := providerFromPath(w, r)
	if !ok {
		return
	}
	conn, err := a.store.GetGitConnection(r.Context(), accountID(r), provider)
	if isNotFound(err) {
		writeError(w, http.StatusConflict, "save the OAuth application first")
		return
	} else if err != nil {
		internalError(w, err)
		return
	}
	app, err := a.gitApp(conn)
	if err != nil {
		internalError(w, err)
		return
	}
	state := newToken()
	if err := a.store.StartGitApproval(r.Context(), accountID(r), provider, hex.EncodeToString(hashToken(state))); err != nil {
		internalError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"url": a.githost.AuthorizeURL(provider, app, state)})
}

var oauthCode = regexp.MustCompile(`^[A-Za-z0-9._~-]{1,512}$`)

// handleGitHostCallback is where the git host sends the browser back. The
// state proves this browser started the approval a moment ago.
func (a *API) handleGitHostCallback(w http.ResponseWriter, r *http.Request) {
	provider, ok := providerFromPath(w, r)
	if !ok {
		return
	}
	back := func(param, value string) {
		http.Redirect(w, r, "/settings?"+param+"="+url.QueryEscape(value), http.StatusSeeOther)
	}
	name := map[string]string{githost.GitLab: "GitLab", githost.Bitbucket: "Bitbucket"}[provider]
	code, state := r.URL.Query().Get("code"), r.URL.Query().Get("state")
	ctx, userID := r.Context(), accountID(r)
	fresh, err := a.store.FinishGitApproval(ctx, userID, provider, hex.EncodeToString(hashToken(state)))
	if err != nil {
		internalError(w, err)
		return
	}
	if !fresh || state == "" || !oauthCode.MatchString(code) {
		back("git_error", "The link from "+name+" was not valid or has expired. Please connect again.")
		return
	}
	conn, err := a.store.GetGitConnection(ctx, userID, provider)
	if err != nil {
		internalError(w, err)
		return
	}
	app, err := a.gitApp(conn)
	if err != nil {
		internalError(w, err)
		return
	}
	tok, err := a.githost.Exchange(ctx, provider, app, code)
	if err != nil {
		log.Printf("connecting %s: %v", provider, err)
		back("git_error", name+" did not accept the connection. Check the application's id, secret and callback address. ("+err.Error()+")")
		return
	}
	username, err := a.githost.Username(ctx, provider, tok.Access)
	if err != nil {
		back("git_error", name+" approved, but its API refused the new token: "+err.Error())
		return
	}
	if err := a.saveGitToken(ctx, userID, provider, tok, username); err != nil {
		internalError(w, err)
		return
	}
	back("git", provider)
}

func (a *API) saveGitToken(ctx context.Context, userID int64, provider string, tok githost.Token, username string) error {
	var refresh []byte
	if tok.Refresh != "" {
		refresh = a.cfg.Secrets.Seal([]byte(tok.Refresh))
	}
	return a.store.SetGitTokens(ctx, userID, provider, a.cfg.Secrets.Seal([]byte(tok.Access)), refresh, tok.ExpiresAt, username)
}

var errGitNotConnected = errors.New("not connected")

// gitToken returns an access token for the account's connection, getting a
// new one first when the stored one is about to run out.
func (a *API) gitToken(ctx context.Context, userID int64, provider string) (string, error) {
	conn, err := a.store.GetGitConnection(ctx, userID, provider)
	if isNotFound(err) || err == nil && !conn.Connected() {
		return "", errGitNotConnected
	} else if err != nil {
		return "", err
	}
	if conn.ExpiresAt == nil || time.Until(*conn.ExpiresAt) > time.Minute {
		access, err := a.cfg.Secrets.Open(conn.AccessToken)
		return string(access), err
	}
	if conn.RefreshToken == nil {
		return "", errGitNotConnected
	}
	refresh, err := a.cfg.Secrets.Open(conn.RefreshToken)
	if err != nil {
		return "", err
	}
	app, err := a.gitApp(conn)
	if err != nil {
		return "", err
	}
	tok, err := a.githost.Refresh(ctx, provider, app, string(refresh))
	var apiErr *githost.APIError
	if errors.As(err, &apiErr) && (apiErr.Status == 400 || apiErr.Status == 401) {
		// The approval was withdrawn, or the refresh token was used up.
		if cerr := a.store.ClearGitTokens(ctx, userID, provider); cerr != nil {
			log.Printf("clearing %s tokens: %v", provider, cerr)
		}
		return "", errGitNotConnected
	} else if err != nil {
		return "", err
	}
	if tok.Refresh == "" {
		tok.Refresh = string(refresh)
	}
	if err := a.saveGitToken(ctx, userID, provider, tok, ""); err != nil {
		return "", err
	}
	return tok.Access, nil
}

// writeGitError answers for a failed call to a git host.
func writeGitError(w http.ResponseWriter, provider string, err error) {
	if errors.Is(err, errGitNotConnected) {
		writeError(w, http.StatusConflict, "connect "+provider+" in Settings first")
		return
	}
	var apiErr *githost.APIError
	if errors.As(err, &apiErr) {
		writeError(w, http.StatusBadGateway, provider+" answered: "+apiErr.Error())
		return
	}
	log.Printf("%s: %v", provider, err)
	writeError(w, http.StatusBadGateway, "could not reach "+provider)
}

func (a *API) handleGitHostRepos(w http.ResponseWriter, r *http.Request) {
	provider, ok := providerFromPath(w, r)
	if !ok {
		return
	}
	search := strings.TrimSpace(r.URL.Query().Get("search"))
	if len(search) > 100 {
		search = search[:100]
	}
	token, err := a.gitToken(r.Context(), accountID(r), provider)
	if err != nil {
		writeGitError(w, provider, err)
		return
	}
	repos, err := a.githost.Repos(r.Context(), provider, token, search)
	if err != nil {
		writeGitError(w, provider, err)
		return
	}
	writeJSON(w, http.StatusOK, repos)
}

// handleConnectRepository adds the site's deploy key and webhook to its
// repository through the account's connection, so nobody has to paste them.
func (a *API) handleConnectRepository(w http.ResponseWriter, r *http.Request) {
	site, ok := a.siteFromPath(w, r)
	if !ok {
		return
	}
	host := protocol.RepoHost(site.RepoURL)
	provider := repoProvider(site.RepoURL)
	switch {
	case site.RepoURL == "":
		writeError(w, http.StatusConflict, "set the repository first")
		return
	case host != githost.Host(provider) || !githost.Valid(provider):
		writeError(w, http.StatusBadRequest, "Keel only connects to repositories on gitlab.com and bitbucket.org")
		return
	case !protocol.RepoUsesSSH(site.RepoURL):
		writeError(w, http.StatusBadRequest, "use the repository's SSH address, so the site deploys with its key")
		return
	case site.DeployKey == "":
		writeError(w, http.StatusConflict, "the server hasn't made the deploy key yet; try again in a moment")
		return
	}
	ctx := r.Context()
	token, err := a.gitToken(ctx, accountID(r), provider)
	if err != nil {
		writeGitError(w, provider, err)
		return
	}
	sealed, err := a.store.SiteWebhookSecret(ctx, site.ID)
	if err != nil {
		internalError(w, err)
		return
	}
	secret, err := a.cfg.Secrets.Open(sealed)
	if err != nil {
		internalError(w, err)
		return
	}
	fullName := strings.TrimSuffix(strings.TrimPrefix(site.RepoURL, "git@"+host+":"), ".git")
	keyAdded, err := a.githost.EnsureDeployKey(ctx, provider, token, fullName, "Keel: "+site.Domain, site.DeployKey)
	if err != nil {
		writeGitError(w, provider, err)
		return
	}
	hookAdded, err := a.githost.EnsureWebhook(ctx, provider, token, fullName, a.webhookURL(site), string(secret))
	if err != nil {
		writeGitError(w, provider, err)
		return
	}
	// History says what was added, never the key or the secret.
	params := mustJSON(map[string]any{"repository": fullName, "provider": provider, "key_added": keyAdded, "webhook_added": hookAdded})
	if err := a.store.RecordJob(ctx, site.UserID, site.ServerID, store.SiteRef(site.ID), "site.repo.connect", params, true, ""); err != nil {
		log.Printf("recording a repository connection on site %d: %v", site.ID, err)
	}
	writeJSON(w, http.StatusOK, map[string]bool{"key_added": keyAdded, "webhook_added": hookAdded})
}

package api

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/arman-arif/control-portal/panel/store"
	"github.com/arman-arif/control-portal/protocol"
)

const maxWebhookBody = 5 << 20

// repoProvider is whose webhook format a repository's host speaks. Any host
// Keel doesn't know by name is taken to be a self-hosted GitLab.
func repoProvider(repoURL string) string {
	switch protocol.RepoHost(repoURL) {
	case protocol.HostGitHub:
		return "github"
	case protocol.HostBitbucket:
		return "bitbucket"
	}
	return "gitlab"
}

func (a *API) webhookURL(s store.Site) string {
	return a.cfg.PublicURL + "/api/hooks/" + repoProvider(s.RepoURL) + "/" + strconv.FormatInt(s.ID, 10)
}

func deployScript(s store.Site) string {
	if s.DeployScript != nil {
		return *s.DeployScript
	}
	return protocol.DefaultDeployScript(s.Type)
}

func (a *API) deployParams(s store.Site) protocol.Deploy {
	d := protocol.Deploy{Site: a.siteParams(s), RepoURL: s.RepoURL, Branch: s.Branch, Script: deployScript(s), TimeoutMinutes: s.DeployTimeout}
	if protocol.RepoUsesSSH(s.RepoURL) && !protocol.PinnedHost(protocol.RepoHost(s.RepoURL)) {
		d.KnownHosts = s.RepoHostKeys
	}
	return d
}

// handleSetRepository saves where the site deploys from. For an SSH
// repository, the server makes the site's deploy key if it has none.
func (a *API) handleSetRepository(w http.ResponseWriter, r *http.Request) {
	site, ok := a.siteFromPath(w, r)
	if !ok {
		return
	}
	var in struct {
		RepoURL string `json:"repo_url"`
		Branch  string `json:"branch"`
		// InstallationID deploys through the account's GitHub App.
		InstallationID *int64 `json:"installation_id"`
		// HostKeys are the known_hosts lines the user confirmed, for an SSH
		// repository on a host Keel has no keys for.
		HostKeys []string `json:"host_keys"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	repo, err := protocol.NormalizeRepoURL(in.RepoURL)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	host := protocol.RepoHost(repo)
	hostKeys := ""
	if protocol.RepoUsesSSH(repo) && !protocol.PinnedHost(host) {
		switch {
		case len(in.HostKeys) > 0:
			keys, err := protocol.ParseHostKeys(host, strings.Join(in.HostKeys, "\n"))
			if err != nil || len(keys) == 0 {
				writeError(w, http.StatusBadRequest, "those are not SSH host keys of "+host)
				return
			}
			hostKeys = protocol.KnownHostsText(keys)
		case site.RepoHostKeys != "" && protocol.RepoHost(site.RepoURL) == host:
			hostKeys = site.RepoHostKeys // confirmed before, for this host
		default:
			writeJSON(w, http.StatusConflict, map[string]string{"error": "confirm the SSH host keys of " + host + " first", "code": "host_keys_needed", "host": host})
			return
		}
	}
	if in.InstallationID != nil && host != protocol.HostGitHub {
		writeError(w, http.StatusBadRequest, "the GitHub App only reads repositories on github.com")
		return
	}
	if in.InstallationID != nil {
		// The app clones over https with a token, and must be able to read the repository.
		repo, err = a.checkAppRepo(r.Context(), accountID(r), *in.InstallationID, repo)
		if isNotFound(err) {
			writeError(w, http.StatusConflict, "no GitHub App is set up")
			return
		} else if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	branch := strings.TrimSpace(in.Branch)
	if branch == "" {
		branch = protocol.DefaultDeployBranch
	}
	if err := protocol.ValidateBranch(branch); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	userID := accountID(r)
	site, err = a.store.SetSiteRepo(r.Context(), userID, site.ID, repo, branch, hostKeys, a.cfg.Secrets.Seal([]byte(newToken())))
	if err != nil {
		internalError(w, err)
		return
	}
	if err := a.store.SetSiteGitHubSource(r.Context(), userID, site.ID, in.InstallationID); err != nil {
		internalError(w, err)
		return
	}
	site.GitHubInstallationID = in.InstallationID
	if protocol.RepoUsesSSH(repo) && site.DeployKey == "" {
		if _, err := a.jobs.Enqueue(r.Context(), userID, site.ServerID, store.SiteRef(site.ID), protocol.ActionSiteDeployKey, a.siteParams(site)); err != nil {
			internalError(w, err)
			return
		}
	}
	writeJSON(w, http.StatusOK, a.viewSite(site))
}

// handleScanHostKeys asks the site's server which SSH host keys a
// repository's host shows it, for the user to compare with what the host's
// admin publishes before trusting them.
func (a *API) handleScanHostKeys(w http.ResponseWriter, r *http.Request) {
	site, ok := a.siteFromPath(w, r)
	if !ok {
		return
	}
	var in struct {
		RepoURL string `json:"repo_url"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	repo, err := protocol.NormalizeRepoURL(in.RepoURL)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	host := protocol.RepoHost(repo)
	if !protocol.RepoUsesSSH(repo) || protocol.PinnedHost(host) {
		writeError(w, http.StatusBadRequest, "Keel already has the host keys of "+host)
		return
	}
	res, err := a.runToolJob(r.Context(), site.ServerID, protocol.Job{Action: protocol.ActionHostKeyScan, Params: mustJSON(protocol.HostKeyScan{Host: host})})
	if err != nil {
		writeAPIError(w, err)
		return
	}
	// Parse again here: only well-formed lines for this host go to the browser and back.
	var scanned []protocol.HostKey
	if err := json.Unmarshal(res.Result, &scanned); err != nil {
		writeError(w, http.StatusBadGateway, "the server sent host keys Keel couldn't read")
		return
	}
	keys, err := protocol.ParseHostKeys(host, protocol.KnownHostsText(scanned))
	if err != nil || len(keys) == 0 {
		writeError(w, http.StatusBadGateway, "the server sent host keys Keel couldn't read")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"host": host, "keys": keys})
}

func (a *API) handleWebhookSecret(w http.ResponseWriter, r *http.Request) {
	site, ok := a.siteFromPath(w, r)
	if !ok {
		return
	}
	sealed, err := a.store.SiteWebhookSecret(r.Context(), site.ID)
	if isNotFound(err) {
		writeError(w, http.StatusNotFound, "set the repository first")
		return
	} else if err != nil {
		internalError(w, err)
		return
	}
	secret, err := a.cfg.Secrets.Open(sealed)
	if err != nil {
		internalError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]string{"secret": string(secret)})
}

func (a *API) handleSetDeployScript(w http.ResponseWriter, r *http.Request) {
	site, ok := a.siteFromPath(w, r)
	if !ok {
		return
	}
	var in struct {
		Script         *string `json:"script"` // null goes back to the default
		TimeoutMinutes int     `json:"timeout_minutes"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	if in.TimeoutMinutes == 0 {
		in.TimeoutMinutes = site.DeployTimeout
	}
	if in.TimeoutMinutes < 1 || in.TimeoutMinutes > protocol.MaxDeployTimeout {
		writeError(w, http.StatusBadRequest, "the timeout must be 1 to "+strconv.Itoa(protocol.MaxDeployTimeout)+" minutes")
		return
	}
	if in.Script != nil {
		script := strings.ReplaceAll(*in.Script, "\r\n", "\n")
		if len(script) > protocol.MaxDeployScript {
			writeError(w, http.StatusBadRequest, "the deploy script is too long")
			return
		}
		in.Script = &script
	}
	site, err := a.store.SetSiteDeployScript(r.Context(), accountID(r), site.ID, in.Script, in.TimeoutMinutes)
	if err != nil {
		internalError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, a.viewSite(site))
}

// startDeploy queues a deploy, or explains why the site can't deploy yet.
func (a *API) startDeploy(ctx context.Context, site store.Site, trigger, sha, message string) (store.Deployment, int, string) {
	switch {
	case site.RepoURL == "":
		return store.Deployment{}, http.StatusConflict, "set the repository first"
	case protocol.RepoUsesSSH(site.RepoURL) && site.DeployKey == "":
		return store.Deployment{}, http.StatusConflict, "the server hasn't made the deploy key yet; try again in a moment"
	case site.Status == store.SiteDeleting:
		return store.Deployment{}, http.StatusConflict, "this site is being deleted"
	}
	p := a.deployParams(site)
	// A running app is restarted once the new code is in place.
	if app, err := a.store.AppWorker(ctx, site.ID); err == nil && app.Enabled {
		p.RestartWorker = app.ID
	} else if err != nil && !isNotFound(err) {
		log.Printf("internal error: %v", err)
		return store.Deployment{}, http.StatusInternalServerError, "internal error"
	}
	if err := p.Validate(); err != nil {
		return store.Deployment{}, http.StatusConflict, err.Error()
	}
	job, err := a.jobs.Enqueue(ctx, site.UserID, site.ServerID, store.SiteRef(site.ID), protocol.ActionSiteDeploy, p)
	if err != nil {
		log.Printf("internal error: %v", err)
		return store.Deployment{}, http.StatusInternalServerError, "internal error"
	}
	d, err := a.store.CreateDeployment(ctx, site.ID, job.ID, trigger, sha, message)
	if err != nil {
		log.Printf("internal error: %v", err)
		return store.Deployment{}, http.StatusInternalServerError, "internal error"
	}
	return d, 0, ""
}

func (a *API) handleDeploy(w http.ResponseWriter, r *http.Request) {
	site, ok := a.siteFromPath(w, r)
	if !ok {
		return
	}
	d, status, msg := a.startDeploy(r.Context(), site, "manual", "", "")
	if status != 0 {
		writeError(w, status, msg)
		return
	}
	writeJSON(w, http.StatusAccepted, d)
}

func (a *API) handleListDeployments(w http.ResponseWriter, r *http.Request) {
	site, ok := a.siteFromPath(w, r)
	if !ok {
		return
	}
	list, err := a.store.ListDeployments(r.Context(), accountID(r), site.ID, 30)
	if err != nil {
		internalError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, list)
}

// hookRequest reads a site webhook: the site's id from the path, the body,
// and the site's webhook secret, which the caller checks the request against.
func (a *API) hookRequest(w http.ResponseWriter, r *http.Request) (id int64, body, secret []byte, ok bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusNotFound, "unknown webhook")
		return 0, nil, nil, false
	}
	body, err = io.ReadAll(http.MaxBytesReader(w, r.Body, maxWebhookBody))
	if err != nil {
		writeError(w, http.StatusRequestEntityTooLarge, "payload too large")
		return 0, nil, nil, false
	}
	sealed, err := a.store.SiteWebhookSecret(r.Context(), id)
	if isNotFound(err) {
		writeError(w, http.StatusNotFound, "unknown webhook")
		return 0, nil, nil, false
	} else if err != nil {
		internalError(w, err)
		return 0, nil, nil, false
	}
	if secret, err = a.cfg.Secrets.Open(sealed); err != nil {
		internalError(w, err)
		return 0, nil, nil, false
	}
	return id, body, secret, true
}

// hookPush deploys the site if the push was to its branch. branch is "" when
// the push was to something else, described by what.
func (a *API) hookPush(w http.ResponseWriter, r *http.Request, siteID int64, branch, what string, deleted bool, sha, message string) {
	site, err := a.store.GetSiteByID(r.Context(), siteID)
	if err != nil {
		internalError(w, err)
		return
	}
	if branch != site.Branch {
		writeJSON(w, http.StatusAccepted, map[string]string{"status": "ignored", "reason": "push to " + what + ", not " + site.Branch})
		return
	}
	if deleted {
		writeJSON(w, http.StatusAccepted, map[string]string{"status": "ignored", "reason": "the branch was deleted"})
		return
	}
	message, _, _ = strings.Cut(message, "\n")
	d, status, msg := a.startDeploy(r.Context(), site, "push", truncate(sha, 64), truncate(message, 500))
	if status != 0 {
		writeError(w, status, msg)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"status": "deploying", "deployment": d.ID})
}

// handleGitHubWebhook deploys a site when GitHub reports a push to its branch.
// The request is trusted only if it is signed with the site's webhook secret.
func (a *API) handleGitHubWebhook(w http.ResponseWriter, r *http.Request) {
	id, body, secret, ok := a.hookRequest(w, r)
	if !ok {
		return
	}
	if !validSignature(secret, body, r.Header.Get("X-Hub-Signature-256")) {
		writeError(w, http.StatusUnauthorized, "bad signature")
		return
	}

	switch event := r.Header.Get("X-GitHub-Event"); event {
	case "ping":
		writeJSON(w, http.StatusOK, map[string]string{"status": "pong"})
		return
	case "push":
	default:
		writeJSON(w, http.StatusAccepted, map[string]string{"status": "ignored", "reason": "event " + event + " is not a push"})
		return
	}
	// GitHub sends JSON, or a form with the JSON in "payload".
	if strings.HasPrefix(r.Header.Get("Content-Type"), "application/x-www-form-urlencoded") {
		form, err := url.ParseQuery(string(body))
		if err != nil {
			writeError(w, http.StatusBadRequest, "bad form body")
			return
		}
		body = []byte(form.Get("payload"))
	}
	var push struct {
		Ref        string `json:"ref"`
		After      string `json:"after"`
		Deleted    bool   `json:"deleted"`
		HeadCommit *struct {
			ID      string `json:"id"`
			Message string `json:"message"`
		} `json:"head_commit"`
	}
	if err := json.Unmarshal(body, &push); err != nil {
		writeError(w, http.StatusBadRequest, "bad push payload")
		return
	}
	sha, message := push.After, ""
	if push.HeadCommit != nil {
		sha, message = push.HeadCommit.ID, push.HeadCommit.Message
	}
	branch, _ := strings.CutPrefix(push.Ref, "refs/heads/")
	if branch == push.Ref {
		branch = "" // a tag or something else
	}
	a.hookPush(w, r, id, branch, push.Ref, push.Deleted, sha, message)
}

// handleGitLabWebhook deploys a site when GitLab, gitlab.com or self-hosted,
// reports a push to its branch. GitLab doesn't sign: it sends the secret
// itself in X-Gitlab-Token, which is compared in constant time.
func (a *API) handleGitLabWebhook(w http.ResponseWriter, r *http.Request) {
	id, body, secret, ok := a.hookRequest(w, r)
	if !ok {
		return
	}
	if subtle.ConstantTimeCompare([]byte(r.Header.Get("X-Gitlab-Token")), secret) != 1 {
		writeError(w, http.StatusUnauthorized, "bad secret token")
		return
	}
	if event := r.Header.Get("X-Gitlab-Event"); event != "Push Hook" {
		writeJSON(w, http.StatusAccepted, map[string]string{"status": "ignored", "reason": "event " + event + " is not a push"})
		return
	}
	var push struct {
		Ref         string `json:"ref"`
		After       string `json:"after"`
		CheckoutSHA string `json:"checkout_sha"`
		Commits     []struct {
			ID      string `json:"id"`
			Message string `json:"message"`
		} `json:"commits"`
	}
	if err := json.Unmarshal(body, &push); err != nil {
		writeError(w, http.StatusBadRequest, "bad push payload")
		return
	}
	sha, message := push.After, ""
	if push.CheckoutSHA != "" {
		sha = push.CheckoutSHA
	}
	for _, c := range push.Commits {
		if c.ID == sha {
			message = c.Message
		}
	}
	branch, _ := strings.CutPrefix(push.Ref, "refs/heads/")
	if branch == push.Ref {
		branch = ""
	}
	// GitLab reports a deleted branch as a push to forty zeros.
	deleted := push.After != "" && strings.Trim(push.After, "0") == ""
	a.hookPush(w, r, id, branch, push.Ref, deleted, sha, message)
}

// handleBitbucketWebhook deploys a site when Bitbucket Cloud reports a push
// to its branch. Bitbucket signs the body with the webhook's secret, in
// X-Hub-Signature.
func (a *API) handleBitbucketWebhook(w http.ResponseWriter, r *http.Request) {
	id, body, secret, ok := a.hookRequest(w, r)
	if !ok {
		return
	}
	if !validSignature(secret, body, r.Header.Get("X-Hub-Signature")) {
		writeError(w, http.StatusUnauthorized, "bad signature; set the webhook's secret in Bitbucket")
		return
	}
	if event := r.Header.Get("X-Event-Key"); event != "repo:push" {
		writeJSON(w, http.StatusAccepted, map[string]string{"status": "ignored", "reason": "event " + event + " is not a push"})
		return
	}
	type ref struct {
		Type   string `json:"type"`
		Name   string `json:"name"`
		Target struct {
			Hash    string `json:"hash"`
			Message string `json:"message"`
		} `json:"target"`
	}
	var push struct {
		Push struct {
			Changes []struct {
				New *ref `json:"new"`
				Old *ref `json:"old"`
			} `json:"changes"`
		} `json:"push"`
	}
	if err := json.Unmarshal(body, &push); err != nil {
		writeError(w, http.StatusBadRequest, "bad push payload")
		return
	}
	site, err := a.store.GetSiteByID(r.Context(), id)
	if err != nil {
		internalError(w, err)
		return
	}
	// One push can move several branches; only the site's own matters.
	for _, c := range push.Push.Changes {
		if c.New != nil && c.New.Type == "branch" && c.New.Name == site.Branch {
			a.hookPush(w, r, id, c.New.Name, c.New.Name, false, c.New.Target.Hash, c.New.Target.Message)
			return
		}
		if c.New == nil && c.Old != nil && c.Old.Type == "branch" && c.Old.Name == site.Branch {
			a.hookPush(w, r, id, c.Old.Name, c.Old.Name, true, "", "")
			return
		}
	}
	a.hookPush(w, r, id, "", "other branches or tags", false, "", "")
}

func validSignature(secret, body []byte, header string) bool {
	sig, ok := strings.CutPrefix(header, "sha256=")
	if !ok {
		return false
	}
	got, err := hex.DecodeString(sig)
	if err != nil {
		return false
	}
	mac := hmac.New(sha256.New, secret)
	mac.Write(body)
	return hmac.Equal(got, mac.Sum(nil))
}

// deployJobFinished records what deploy jobs produced.
func (a *API) deployJobFinished(ctx context.Context, job store.Job) {
	if job.SiteID == nil || len(job.Result) == 0 {
		return
	}
	var err error
	switch job.Action {
	case protocol.ActionSiteDeployKey:
		var res protocol.DeployKeyResult
		if json.Unmarshal(job.Result, &res) == nil && strings.HasPrefix(res.PublicKey, "ssh-ed25519 ") && len(res.PublicKey) < 512 {
			err = a.store.SetSiteDeployKey(ctx, *job.SiteID, res.PublicKey)
		} else {
			err = errors.New("the agent returned no usable public key")
		}
	case protocol.ActionSiteDeploy:
		var res protocol.DeployResult
		if json.Unmarshal(job.Result, &res) == nil && res.Commit != "" {
			err = a.store.SetDeploymentCommit(ctx, job.ID, truncate(res.Commit, 64), truncate(res.Message, 500))
		}
	}
	if err != nil {
		log.Printf("recording result of job %d: %v", job.ID, err)
	}
}

// checkAppRepo makes sure the installation can read the repository, and
// returns its https URL with GitHub's spelling of the name.
func (a *API) checkAppRepo(ctx context.Context, userID, installationID int64, repoURL string) (string, error) {
	repos, err := a.appRepos(ctx, userID)
	if err != nil {
		return "", err
	}
	want := strings.TrimSuffix(strings.TrimPrefix(strings.TrimPrefix(repoURL, protocol.GitHubSSHPrefix), protocol.GitHubHTTPSPrefix), ".git")
	for _, r := range repos {
		if r.InstallationID == installationID && strings.EqualFold(r.FullName, want) {
			return protocol.NormalizeRepoURL(protocol.GitHubHTTPSPrefix + r.FullName)
		}
	}
	return "", errors.New("the GitHub App can't read " + want + "; install it on that repository first")
}

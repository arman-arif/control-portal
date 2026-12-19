// Package api holds the panel's HTTP handlers: the JSON API used by the web
// app, the agent endpoints, and the install script.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/arman-arif/control-portal/panel/cloud"
	"github.com/arman-arif/control-portal/panel/githost"
	"github.com/arman-arif/control-portal/panel/github"
	"github.com/arman-arif/control-portal/panel/hub"
	"github.com/arman-arif/control-portal/panel/jobs"
	"github.com/arman-arif/control-portal/panel/mail"
	"github.com/arman-arif/control-portal/panel/secrets"
	"github.com/arman-arif/control-portal/panel/store"
	"github.com/arman-arif/control-portal/protocol"
)

type Config struct {
	PublicURL      string // base URL agents and browsers use to reach the panel
	WebDir         string // built web app (web/dist)
	AgentDir       string // directory holding keel-agent-linux-<arch> binaries
	AllowSignup    bool   // allow sign-up after the first account exists
	TrustProxy     bool   // take the client IP from X-Forwarded-For
	TLSFingerprint string // validated fingerprint new agents pin; empty for none
	ACMEServer     string // ACME directory for site certificates; empty for Let's Encrypt
	Secrets        *secrets.Box
	GitHubAPI      string // https://api.github.com unless set (for tests)
	// CheckStorage tests a backup bucket from the panel; tests replace it.
	CheckStorage func(context.Context, protocol.S3Storage) error
	// SendMail sends an email; tests replace it.
	SendMail func(context.Context, mail.Server, mail.Message) error
	// DeleteFromStorage removes one backup from a bucket; tests replace it.
	DeleteFromStorage func(ctx context.Context, st protocol.S3Storage, location string) error
	GitHubWeb         string // https://github.com unless set (for tests)
	// Cloud talks to cloud providers; tests point it at fakes.
	Cloud *cloud.Client
	// GitHosts talks to gitlab.com and Bitbucket; tests point it at fakes.
	GitHosts *githost.Client
}

type API struct {
	cfg     Config
	store   *store.Store
	hub     *hub.Hub
	jobs    *jobs.Runner
	logins  *rateLimiter
	github  *github.Client
	githost *githost.Client
	cloud   *cloud.Client
	// started is when the panel started: agents get time to reconnect
	// before they are reported offline.
	started time.Time
	// auditPruned is when old audit log entries were last deleted.
	auditPruned time.Time
}

func New(cfg Config, st *store.Store, h *hub.Hub) *API {
	if cfg.GitHubAPI == "" {
		cfg.GitHubAPI = "https://api.github.com"
	}
	if cfg.CheckStorage == nil {
		cfg.CheckStorage = checkStorage
	}
	if cfg.DeleteFromStorage == nil {
		cfg.DeleteFromStorage = deleteFromStorage
	}
	if cfg.SendMail == nil {
		cfg.SendMail = mail.Send
	}
	if cfg.GitHubWeb == "" {
		cfg.GitHubWeb = "https://github.com"
	}
	if cfg.Cloud == nil {
		cfg.Cloud = cloud.New()
	}
	if cfg.GitHosts == nil {
		cfg.GitHosts = githost.New()
	}
	gh := github.New()
	gh.API = cfg.GitHubAPI
	a := &API{cfg: cfg, store: st, hub: h, jobs: jobs.New(st, h), logins: newRateLimiter(5, loginWindow), github: gh, githost: cfg.GitHosts, cloud: cfg.Cloud, started: time.Now()}
	a.jobs.OnFinish = func(ctx context.Context, job store.Job) {
		a.jobFinished(ctx, job)
		a.databaseJobFinished(ctx, job)
		a.deployJobFinished(ctx, job)
		a.backupJobFinished(ctx, job)
	}
	a.jobs.Prepare = func(ctx context.Context, job store.Job) (json.RawMessage, error) {
		switch job.Action {
		case protocol.ActionSiteDeploy:
			return a.prepareDeploy(ctx, job)
		case protocol.ActionBackupCreate, protocol.ActionBackupDelete, protocol.ActionBackupRestore:
			return a.prepareBackupJob(ctx, job)
		case protocol.ActionSiteInstall:
			return a.prepareInstall(ctx, job)
		}
		return a.prepareJob(ctx, job)
	}
	return a
}

// Recover cleans up after the panel stopped with jobs running. Call it once
// before serving.
func (a *API) Recover(ctx context.Context) error {
	return a.jobs.FailInterrupted(ctx)
}

func (a *API) Handler() http.Handler {
	return a.auditMiddleware(csrfGuard(a.routes()))
}

// routes registers every route.
func (a *API) routes() *http.ServeMux {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /api/auth/status", a.handleAuthStatus)
	mux.HandleFunc("POST /api/auth/signup", a.handleSignup)
	mux.HandleFunc("POST /api/auth/login", a.handleLogin)
	mux.HandleFunc("POST /api/auth/logout", a.handleLogout)
	mux.Handle("GET /api/auth/me", a.requireUser(a.handleMe))
	mux.Handle("GET /api/audit", a.requireUser(a.handleListAudit))
	mux.HandleFunc("POST /api/auth/2fa", a.handleSecondFactor)
	mux.Handle("GET /api/account/2fa", a.requireUser(a.handleGetTwoFactor))
	mux.Handle("POST /api/account/2fa/totp", a.requireUser(a.handleSetupTOTP))
	mux.Handle("POST /api/account/2fa/totp/confirm", a.requireUser(a.handleConfirmTOTP))
	mux.Handle("POST /api/account/2fa/totp/disable", a.requireUser(a.handleDisableTOTP))
	mux.Handle("POST /api/account/2fa/recovery", a.requireUser(a.handleNewRecoveryCodes))
	mux.HandleFunc("POST /api/auth/2fa/email", a.handleSendLoginEmail)
	mux.Handle("POST /api/account/2fa/email", a.requireUser(a.handleSetupEmail))
	mux.Handle("POST /api/account/2fa/email/confirm", a.requireUser(a.handleConfirmEmail))
	mux.Handle("POST /api/account/2fa/email/disable", a.requireUser(a.handleDisableEmail))
	mux.HandleFunc("POST /api/auth/2fa/passkey", a.handleBeginPasskeyLogin)
	mux.Handle("POST /api/account/2fa/passkeys", a.requireUser(a.handleBeginPasskey))
	mux.Handle("POST /api/account/2fa/passkeys/finish", a.requireUser(a.handleFinishPasskey))
	mux.Handle("PATCH /api/account/2fa/passkeys/{id}", a.requireUser(a.handleRenamePasskey))
	mux.Handle("DELETE /api/account/2fa/passkeys/{id}", a.requireUser(a.handleDeletePasskey))
	mux.Handle("GET /api/team", a.requireUser(a.handleGetTeam))
	mux.Handle("PUT /api/team/settings", a.requireUser(a.handleTeamSettings))
	mux.Handle("POST /api/team/invites", a.requireUser(a.handleCreateInvite))
	mux.Handle("DELETE /api/team/invites/{id}", a.requireUser(a.handleDeleteInvite))
	mux.Handle("PATCH /api/team/members/{id}", a.requireUser(a.handleSetMemberRole))
	mux.Handle("DELETE /api/team/members/{id}", a.requireUser(a.handleRemoveMember))
	mux.HandleFunc("GET /api/invites", a.handleGetInvite)
	mux.HandleFunc("POST /api/invites/accept", a.handleAcceptInvite)

	mux.Handle("GET /api/servers", a.requireUser(a.handleListServers))
	mux.Handle("POST /api/servers", a.requireUser(a.handleCreateServer))
	mux.Handle("GET /api/servers/{id}", a.requireUser(a.handleGetServer))
	mux.Handle("DELETE /api/servers/{id}", a.requireUser(a.handleDeleteServer))
	mux.Handle("POST /api/servers/{id}/install-command", a.requireUser(a.handleInstallCommand))
	mux.Handle("GET /api/servers/{id}/stats", a.requireUser(a.handleServerStats))
	mux.Handle("POST /api/servers/{id}/services/{name}/{action}", a.requireUser(a.handleServiceAction))
	mux.Handle("POST /api/servers/{id}/packages/refresh", a.requireUser(a.handleRefreshPackages))
	mux.Handle("POST /api/servers/{id}/stack/install", a.requireUser(a.handleStackInstall))
	mux.Handle("GET /api/servers/{id}/sites", a.requireUser(a.handleListSites))
	mux.Handle("POST /api/servers/{id}/sites", a.requireUser(a.handleCreateSite))
	mux.Handle("GET /api/sites/{id}", a.requireUser(a.handleGetSite))
	mux.Handle("PATCH /api/sites/{id}", a.requireUser(a.handleUpdateSite))
	mux.Handle("DELETE /api/sites/{id}", a.requireUser(a.handleDeleteSite))
	mux.Handle("POST /api/sites/{id}/ssl", a.requireUser(a.handleIssueSSL))
	mux.Handle("PUT /api/sites/{id}/repository", a.requireUser(a.handleSetRepository))
	mux.Handle("POST /api/sites/{id}/repository/host-keys", a.requireUser(a.handleScanHostKeys))
	mux.Handle("GET /api/sites/{id}/webhook-secret", a.requireUser(a.handleWebhookSecret))
	mux.Handle("PUT /api/sites/{id}/deploy-script", a.requireUser(a.handleSetDeployScript))
	mux.Handle("POST /api/sites/{id}/deploy", a.requireUser(a.handleDeploy))
	mux.Handle("GET /api/sites/{id}/deployments", a.requireUser(a.handleListDeployments))
	mux.Handle("GET /api/sites/{id}/env", a.requireUser(a.handleReadEnv))
	mux.Handle("PUT /api/sites/{id}/env", a.requireUser(a.handleWriteEnv))
	// Signed with the site's webhook secret instead of a session.
	mux.HandleFunc("POST /api/hooks/github/{id}", a.handleGitHubWebhook)
	mux.HandleFunc("POST /api/hooks/gitlab/{id}", a.handleGitLabWebhook)
	mux.HandleFunc("POST /api/hooks/bitbucket/{id}", a.handleBitbucketWebhook)
	mux.Handle("GET /api/github-app", a.requireUser(a.handleGetGitHubApp))
	mux.Handle("DELETE /api/github-app", a.requireUser(a.handleDeleteGitHubApp))
	mux.Handle("POST /api/github-app/manifest", a.requireUser(a.handleGitHubAppManifest))
	mux.Handle("GET /api/github-app/callback", a.requireUser(a.handleGitHubAppCallback))
	mux.Handle("GET /api/github-app/repositories", a.requireUser(a.handleGitHubAppRepos))
	// Signed with the app's webhook secret instead of a session.
	mux.HandleFunc("POST /api/hooks/github-app", a.handleGitHubAppWebhook)
	mux.Handle("GET /api/cloud-accounts", a.requireUser(a.handleListCloudAccounts))
	mux.Handle("POST /api/cloud-accounts", a.requireUser(a.handleCreateCloudAccount))
	mux.Handle("DELETE /api/cloud-accounts/{id}", a.requireUser(a.handleDeleteCloudAccount))
	mux.Handle("GET /api/cloud-accounts/{id}/options", a.requireUser(a.handleCloudOptions))
	mux.Handle("GET /api/servers/{id}/cloud", a.requireUser(a.handleServerCloud))
	mux.Handle("GET /api/git-hosts", a.requireUser(a.handleListGitHosts))
	mux.Handle("PUT /api/git-hosts/{provider}", a.requireUser(a.handleSaveGitApp))
	mux.Handle("DELETE /api/git-hosts/{provider}", a.requireUser(a.handleDeleteGitHost))
	mux.Handle("POST /api/git-hosts/{provider}/connect", a.requireUser(a.handleConnectGitHost))
	mux.Handle("GET /api/git-hosts/{provider}/callback", a.requireUser(a.handleGitHostCallback))
	mux.Handle("GET /api/git-hosts/{provider}/repositories", a.requireUser(a.handleGitHostRepos))
	mux.Handle("POST /api/sites/{id}/repository/connect", a.requireUser(a.handleConnectRepository))
	mux.Handle("GET /api/servers/{id}/databases", a.requireUser(a.handleListDatabases))
	mux.Handle("POST /api/servers/{id}/databases", a.requireUser(a.handleCreateDatabase))
	mux.Handle("DELETE /api/databases/{id}", a.requireUser(a.handleDeleteDatabase))
	mux.Handle("POST /api/servers/{id}/database-users", a.requireUser(a.handleCreateDBUser))
	mux.Handle("PUT /api/database-users/{id}/databases", a.requireUser(a.handleSetDBUserDatabases))
	mux.Handle("GET /api/database-users/{id}/password", a.requireUser(a.handleRevealDBPassword))
	mux.Handle("POST /api/database-users/{id}/password", a.requireUser(a.handleResetDBPassword))
	mux.Handle("DELETE /api/database-users/{id}", a.requireUser(a.handleDeleteDBUser))

	mux.Handle("GET /api/sites/{id}/backups", a.requireUser(a.handleListSiteBackups))
	mux.Handle("POST /api/sites/{id}/backups", a.requireUser(a.handleCreateSiteBackup))
	mux.Handle("PUT /api/sites/{id}/backup-databases", a.requireUser(a.handleSetSiteBackupDatabases))
	mux.Handle("GET /api/databases/{id}/backups", a.requireUser(a.handleListDatabaseBackups))
	mux.Handle("POST /api/databases/{id}/backups", a.requireUser(a.handleCreateDatabaseBackup))
	mux.Handle("GET /api/servers/{id}/backups", a.requireUser(a.handleListServerBackups))
	mux.Handle("GET /api/smtp", a.requireUser(a.handleGetSMTP))
	mux.Handle("PUT /api/smtp", a.requireUser(a.handleSaveSMTP))
	mux.Handle("DELETE /api/smtp", a.requireUser(a.handleDeleteSMTP))
	mux.Handle("POST /api/smtp/test", a.requireUser(a.handleTestSMTP))
	mux.Handle("GET /api/storage-destinations", a.requireUser(a.handleListDestinations))
	mux.Handle("POST /api/storage-destinations", a.requireUser(a.handleCreateDestination))
	mux.Handle("POST /api/storage-destinations/test", a.requireUser(a.handleTestDestination))
	mux.Handle("DELETE /api/storage-destinations/{id}", a.requireUser(a.handleDeleteDestination))
	mux.Handle("GET /api/storage-destinations/{id}/backups", a.requireUser(a.handleListDestinationBackups))
	mux.Handle("DELETE /api/backups/{id}", a.requireUser(a.handleDeleteBackup))
	mux.Handle("POST /api/backups/{id}/restore", a.requireUser(a.handleRestoreBackup))
	mux.Handle("GET /api/sites/{id}/staging", a.requireUser(a.handleListStaging))
	mux.Handle("POST /api/sites/{id}/staging", a.requireUser(a.handleCreateStaging))
	mux.Handle("POST /api/sites/{id}/push", a.requireUser(a.handlePushStaging))
	mux.Handle("GET /api/sites/{id}/backup-schedule", a.requireUser(a.handleGetSchedule))
	mux.Handle("PUT /api/sites/{id}/backup-schedule", a.requireUser(a.handleSetSchedule))
	mux.Handle("GET /api/databases/{id}/backup-schedule", a.requireUser(a.handleGetSchedule))
	mux.Handle("PUT /api/databases/{id}/backup-schedule", a.requireUser(a.handleSetSchedule))
	// Database browser: tables, rows, row edits and a SQL box, as database root.
	mux.Handle("GET /api/databases/{id}/tables", a.requireUser(a.handleListTables))
	mux.Handle("GET /api/databases/{id}/tables/{table}/rows", a.requireUser(a.handleTableRows))
	mux.Handle("POST /api/databases/{id}/tables/{table}/rows", a.requireUser(a.handleChangeRow))
	mux.Handle("POST /api/databases/{id}/sql", a.requireUser(a.handleRunSQL))
	mux.Handle("PUT /api/servers/{id}/root-tools", a.requireUser(a.handleSetRootTools))
	mux.Handle("GET /api/servers/{id}/cron", a.requireUser(a.handleListCron))
	mux.Handle("POST /api/servers/{id}/cron", a.requireUser(a.handleCreateCron))
	mux.Handle("PUT /api/cron/{id}", a.requireUser(a.handleUpdateCron))
	mux.Handle("DELETE /api/cron/{id}", a.requireUser(a.handleDeleteCron))
	mux.Handle("POST /api/cron/{id}/run", a.requireUser(a.handleRunCron))
	mux.Handle("GET /api/servers/{id}/firewall", a.requireUser(a.handleGetFirewall))
	mux.Handle("POST /api/servers/{id}/firewall", a.requireUser(a.handleChangeFirewall))
	mux.Handle("POST /api/servers/{id}/firewall/install", a.requireUser(a.handleInstallFirewall))
	mux.Handle("GET /api/servers/{id}/system-users", a.requireUser(a.handleListServerUsers))
	mux.Handle("POST /api/servers/{id}/system-users", a.requireUser(a.handleCreateServerUser))
	mux.Handle("DELETE /api/servers/{id}/system-users/{name}", a.requireUser(a.handleDeleteServerUser))
	mux.Handle("PUT /api/servers/{id}/system-users/{name}/sudo", a.requireUser(a.handleSetServerUserSudo))
	mux.Handle("POST /api/servers/{id}/system-users/{name}/keys", a.requireUser(a.handleAddSSHKey))
	mux.Handle("DELETE /api/servers/{id}/system-users/{name}/keys", a.requireUser(a.handleRemoveSSHKey))
	// File manager: ?site_id= or ?root=1 picks the scope, ?path= the file.
	mux.Handle("GET /api/servers/{id}/files", a.requireUser(a.handleListFiles))
	mux.Handle("GET /api/servers/{id}/files/content", a.requireUser(a.handleReadFile))
	mux.Handle("PUT /api/servers/{id}/files/content", a.requireUser(a.handleWriteFile))
	mux.Handle("GET /api/servers/{id}/files/download", a.requireUser(a.handleDownloadFile))
	mux.Handle("POST /api/servers/{id}/files/upload", a.requireUser(a.handleUploadFile))
	mux.Handle("POST /api/servers/{id}/files/op", a.requireUser(a.handleFileOp))
	mux.Handle("GET /api/sites/{id}/workers", a.requireUser(a.handleListWorkers))
	mux.Handle("POST /api/sites/{id}/workers", a.requireUser(a.handleCreateWorker))
	mux.Handle("PUT /api/workers/{id}", a.requireUser(a.handleUpdateWorker))
	mux.Handle("DELETE /api/workers/{id}", a.requireUser(a.handleDeleteWorker))
	mux.Handle("POST /api/workers/{id}/restart", a.requireUser(a.handleRestartWorker))
	mux.Handle("GET /api/workers/{id}/log", a.requireUser(a.handleWorkerLog))
	mux.Handle("GET /api/servers/{id}/jobs", a.requireUser(a.handleListJobs))
	mux.Handle("GET /api/jobs/{id}", a.requireUser(a.handleGetJob))

	mux.HandleFunc("POST /api/agent/register", a.handleAgentRegister)
	mux.HandleFunc("GET /api/agent/ws", a.handleAgentWS)

	mux.HandleFunc("GET /install.sh", a.handleInstallScript)
	mux.HandleFunc("GET /downloads/{file}", a.handleDownload)

	mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, "not found")
	})
	mux.Handle("/", spaHandler(a.cfg.WebDir))
	return mux
}

// csrfGuard requires a custom header on state-changing browser API calls.
// Browsers cannot add custom headers to cross-site requests without a CORS
// preflight, which the panel never approves. Agent endpoints authenticate
// with their own tokens and are exempt.
func csrfGuard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead &&
			strings.HasPrefix(r.URL.Path, "/api/") && !strings.HasPrefix(r.URL.Path, "/api/agent/") && !strings.HasPrefix(r.URL.Path, "/api/hooks/") &&
			r.Header.Get("X-Keel-Request") != "1" {
			writeError(w, http.StatusForbidden, "missing X-Keel-Request header")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// spaHandler serves the built web app, falling back to index.html so client
// side routes work on reload.
func spaHandler(dir string) http.Handler {
	files := http.FileServer(http.Dir(dir))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := filepath.Join(dir, filepath.FromSlash(filepath.Clean("/"+r.URL.Path)))
		if info, err := os.Stat(path); err == nil && !info.IsDir() {
			files.ServeHTTP(w, r)
			return
		}
		index := filepath.Join(dir, "index.html")
		if _, err := os.Stat(index); err != nil {
			http.Error(w, "web app not built; run `npm run build` in web/", http.StatusNotFound)
			return
		}
		http.ServeFile(w, r, index)
	})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func internalError(w http.ResponseWriter, err error) {
	log.Printf("internal error: %v", err)
	writeError(w, http.StatusInternalServerError, "internal error")
}

func readJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if err := json.NewDecoder(r.Body).Decode(v); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return false
	}
	return true
}

func (a *API) clientIP(r *http.Request) string {
	if a.cfg.TrustProxy {
		if fwd := r.Header.Get("X-Forwarded-For"); fwd != "" {
			ip, _, _ := strings.Cut(fwd, ",")
			return strings.TrimSpace(ip)
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func isNotFound(err error) bool { return errors.Is(err, store.ErrNotFound) }

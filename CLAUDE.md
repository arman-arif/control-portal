# Keel (repo: control-portal)

Self-hosted control panel for servers and their sites. A **panel** (Go API + PostgreSQL + built web app) runs on its own machine; each managed server runs a **keel-agent** that dials *out* to the panel over a WebSocket. The agent only runs actions from the fixed allow-list in `protocol/protocol.go`, never arbitrary shell. Product blueprint and milestones: `docs/SPEC.md`. User-facing setup and settings: `README.md`.

## Stack (do not change without asking Ariful)

- Go, standard library `net/http` with 1.22+ pattern routing. No web framework.
- PostgreSQL via `github.com/jackc/pgx/v5`. Migrations are `panel/store/migrations/NNN_*.sql`, embedded and applied on panel start. Add a new numbered file; never edit an applied one.
- Panel ↔ agent: `github.com/coder/websocket`; message types live in `protocol/`.
- Dependencies are pinned to versions that build on **Go 1.24**. Always run Go with `GOTOOLCHAIN=local`. `go get`/`go mod tidy` can raise the `go` line in `go.mod` when a dependency (even a test-only one) needs a newer Go: keep it at `go 1.24.7` and pin that dependency to an older version instead (minio-go stays at v7.0.98, rogpeppe/go-internal at v1.14.1).
- Frontend: React 18 in **plain JavaScript (no TypeScript)**, Vite 5, React Router 6.
- Tailwind CSS v4 via `@tailwindcss/vite`. `tailwindcss` and `@tailwindcss/vite` must stay pinned to the **exact same version**.
- **No UI component libraries.** Shared UI bits go in `web/src/components/ui.jsx`.
- Self-hosted first, but keep multi-tenant possible: owned rows carry `user_id`, and queries scope by it.
- Names: product is Keel; binaries, services and env vars use the `keel-`/`KEEL_` prefix.
- Target servers: Ubuntu 22.04 and 24.04 LTS with systemd.

## Layout

- `panel/main.go` commands (`serve | init | fingerprint`), config, DB, HTTP server. `panel/init.go` and `panel/fingerprint.go` the other commands. `panel/api/` routes and handlers (`api.go` has the routes, CSRF guard and SPA server). `panel/hub/` live agent connections, in-memory stats and inventory, direct (unqueued) jobs. `panel/jobs/` the queued job runner (one job at a time per server, `OnFinish` and `Prepare` hooks; `OnFinish` runs under the runner's lock, so it may queue jobs in the store but must never call `Dispatch` or other runner methods). `panel/store/` queries and migrations. `panel/github/` the GitHub App client. `panel/mail/` sends email through the account's SMTP settings (standard library; tests replace `Config.SendMail`). Alerts (`panel/api/alerts.go`, `alert_states`) are run by `API.RunAlerts`; `runAlerts(ctx, now)` is the testable tick and `API.started` the restart grace. `panel/secrets/` AES-256-GCM for values stored in the database (`BYTEA` columns holding nonce‖ciphertext).
- `agent/` the `keel-agent` binary (`register | run | repin | version`). Linux only: it reads `/proc`. `agent/pin.go` holds the HTTP client every panel connection must use, which enforces the TLS pin. `agent/stack.go` holds the fixed install recipes and the dpkg-based inventory; the panel only picks a component and a validated version (`protocol/stack.go`). PHP comes from packages.sury.org (`agent/phprepo.go`); every stack install and package refresh first replaces the deprecated ondrej/php PPA on servers that still list it, because it breaks `apt-get update`. `agent/site.go` sets up sites from fixed templates (system user `k_*`, PHP-FPM pool, Nginx vhost, all files named `keel-<domain>`) and rolls a config back when `nginx -t` or `php-fpm --test` rejects it; the site fields are validated in `protocol/site.go` on both sides. HTTPS (`site.ssl.issue`, and every update of an SSL site) runs `certbot certonly --webroot` against the shared `/var/lib/keel/acme`, then re-renders the vhost with a 443 block once `/etc/letsencrypt/live/keel-<domain>/` exists. Test it with Pebble (`scripts/lxc-dev.sh pebble`).
- `protocol/` envelope, message types, allow-listed services and actions, TLS fingerprints.
- Site status (`creating | updating | deleting | active | failed`) follows the site's jobs through `jobs.Runner.OnFinish`; a site row is deleted only after its `site.delete` job succeeds.
- Databases and database users follow their jobs the same way (`jobs.database_id`, `jobs.database_user_id`). Job params are kept as history, so they never hold secrets: `jobs.Runner.Prepare` adds a database user's password, decrypted from `database_users.password`, only when the job is sent. `agent/database.go` pipes SQL to `mysql` as root over the socket and never logs it; names and passwords are validated in `protocol/database.go` so no escaping is needed, and grants escape `_` (a wildcard in GRANT).
- Deploys (`agent/deploy.go`) run git and the deploy script as the site user (`runAsUser`, never root) with a fixed environment. SSH remotes use the site's key and the GitHub host keys pinned in the agent. Agents return structured output in `JobResult.Result` (stored in `jobs.result`), such as the deployed commit. `POST /api/hooks/github/{site}` is outside sessions and CSRF and trusts only an `X-Hub-Signature-256` made with the site's webhook secret. Repositories may also be on gitlab.com, bitbucket.org or any other host, taken to be a self-hosted GitLab (`protocol.NormalizeRepoURL`, `repoProvider`): `/api/hooks/gitlab/{site}` compares `X-Gitlab-Token` with the secret in constant time, `/api/hooks/bitbucket/{site}` checks `X-Hub-Signature`. The agent pins the SSH keys of the three big hosts (`knownHostsFor`); for any other host the owner confirms the keys from a `site.hostkeys` scan and they travel in `Deploy.KnownHosts` (`sites.repo_host_keys`), parsed strictly by `protocol.ParseHostKeys` on every hop. gitlab.com and Bitbucket can also be connected by OAuth (`panel/githost`, `panel/api/githosts.go`, `git_connections`): the account brings its own OAuth application, the approval's state is stored hashed and used once, tokens are sealed and refreshed in `gitToken`, and they only list repositories and add a site's deploy key and webhook (`POST /api/sites/{id}/repository/connect`); they never go to an agent. Tests fake both hosts through `Config.GitHosts`. Deploy jobs don't change a site's status. A site with `github_installation_id` deploys through the account's GitHub App (`panel/github`, `github_apps` table): `Runner.Prepare` mints a read-only token for that one repository when the job is sent, and the agent gives it to git only through `GIT_CONFIG_*` variables. `POST /api/hooks/github-app` finds the app from `X-GitHub-Hook-Installation-Target-ID` and checks the signature with its secret. Tests fake GitHub with `Config.GitHubAPI`.
- A site's `.env` lives only on the server. `site.env.read`/`site.env.write` go through `hub.RunJob` (answered directly, not queued), so nothing of the content reaches `jobs` or `job_logs`; a save is recorded with `{"redacted":true}`. The agent reads and writes the file as the site user (`agent/env.go`), so a symlinked `.env` or site folder can't reach root's files.
- Backups (`agent/backup.go`, `protocol/backup.go`) go through `agent/storage.go` (`backupFiles`: a local folder or an S3 key prefix via minio-go). S3 storage is per account (`storage_destinations`); its sealed secret key is added to backup, restore and delete jobs by `prepareBackupJob` when they are sent. Local backups are folders under `/var/backups/keel/<location>` (root only): `files.tar.gz` made by `tar` as the site user, `db-<name>.sql.gz` from `mysqldump` as database root, and `manifest.json` (sizes, SHA-256) written last; a failed backup removes its folder. A backup is a site (folder plus the databases in `site_backup_databases`) or one database. Backup jobs carry `jobs.backup_id`, never `site_id`/`database_id`, so they don't change a site's or database's status. `protocol.ParseBackupLocation` checks every location strictly, and the panel only asks the agent to delete a location it recorded in `backups`. Restore (`agent/restore.go`, `backup.restore`) checks dump checksums before dropping a database, keeps a copy of each database in `/var/backups/keel/.before-restore` and loads it back if the load fails, unpacks as the site user into `<site>.keel-restore`, verifies the archive while streaming, then swaps folders; `backups.restore_job_id` tracks the latest restore. Schedules (`panel/api/schedules.go`, `backup_schedules`) are run by `API.RunScheduler`, started in `panel/main.go`; `runSchedules(ctx, now)` is the testable tick. Staging (`panel/api/staging.go`) chains queued jobs; restore params' `requires_backups` are checked and the staging DB password added in `prepareRestore`.
- Server tools (`panel/api/{cron,firewall,users,files,dbbrowser}.go`, matching `agent/` and `protocol/` files) are direct jobs sent with `runToolJob` (409 offline, 504 timeout, 422 when the agent refuses; `apiError`/`writeAPIError` carry the status), except `cron.run` and `firewall.install`, which are queued. Anything acting as root needs `servers.root_tools`, checked by the panel on every request. Each change is recorded with `store.RecordJob` by path, fingerprint, table or operation, never contents, keys, row values or SQL. The file manager runs site operations in `keel-agent fileop` as the site user; the database browser runs `mysql` with `--binary-mode --local-infile=0` (without them the SQL box is a root shell), and the panel builds browse and row-edit SQL with backtick names and hex literals. The firewall refuses changes that would cut off SSH. Deleting users is limited to ones Keel made (`server_users`).
- Workers (`panel/api/workers.go`, `agent/worker.go`, `protocol/worker.go`) follow the cron pattern: rows are the truth, each change rewrites the site's whole Supervisor file (`/etc/supervisor/conf.d/keel-<user>.conf`) through a direct `worker.sync` job under `store.WithWorkerLock`, and commits only if the agent applied it. The command goes in a root-owned script (`/var/lib/keel/workers/`), never in the Supervisor file, so Supervisor parses only names and numbers Keel checked. A stopped worker is left out of the file.
- Site types (`sites.type`, `protocol.SiteTypes`): `php`, `static`, `node`, `python`; the type is fixed at creation. A PHP site is sent to agents with an empty type, as older agents expect. Node and Python sites are apps (`Site.IsApp`): the store picks the lowest free port in `AppPortMin`–`AppPortMax` per server (`sites.port`, unique per server), and the vhost proxies to `127.0.0.1:<port>`, using `$keel_connection` from `/etc/nginx/conf.d/keel-proxy.conf`. An app with no web directory has no `root`, so Nginx can't serve its source. Commands run for a site get `KEEL_PORT`, and the PHP shim on `PATH` only for PHP sites (`sitePath`, `siteVars` in `agent/deploy.go`).
- An app site's web process is a `workers` row of kind `app` (one per site, one process), so it shares the workers' sync, status, log and restart. `protocol.Worker.App` makes the agent export `PORT`, `HOST=127.0.0.1` and, for Node.js, `NODE_ENV=production` in its script only; other workers get just `KEEL_PORT`. `startDeploy` puts a running app's worker id in `Deploy.RestartWorker`, and the agent restarts it after the deploy script.
- Python sites: the `python` stack component is the distribution's Python 3 with venv and pip (inventory from `python3-venv`). `ensureVenv` makes `Site.VenvDir()` (`/home/<user>/venv`, outside the site folder) as the site user when the site is set up; `sitePath` puts its `bin` first and `siteVars` adds `KEEL_VENV`, `VIRTUAL_ENV` and `PYTHONUNBUFFERED=1`.
- One-click installs (`panel/api/site_install.go`, `agent/install.go`, `protocol/install.go`): creating a site with `install` queues `site.create`, then for apps that need one `db.create` and `db.user.create`, then `site.install` on the site (so the site stays `creating` until the app is in). `prepareInstall` refuses to send it unless the database user is active, and adds the password then; stored params never hold it. The agent installs only into a site that still has just Keel's placeholder page, downloads as root into `/var/lib/keel/tmp`, verifies the checksum, and unpacks and writes config as the site user. The PHP frameworks (`protocol.ComposerPackages`) are made with `composer create-project` as the site user in `~/.keel/install` and moved into the site folder; `.env` files are read and written as the site user (`readAsUser`, `writeAsUser`). Starters (`agent/starters.go`) cover the other site types: generators or small templates, then the app's start command (`protocol.InstallStartCommand`). The panel makes the app's worker row when it queues the install and sends it as `SiteInstall.Start`; the install's last step writes the Supervisor file with `workerSync`. Commands run with `runAsUser` are looked up on the agent's own `PATH`, so a site's PHP or Python is called by its full path. `panel/api/install.go` is the agent install script, not this.
- `web/src/` `api.js` (fetch wrapper), `pages/`, `components/`.

## API conventions

- Non-GET `/api/` requests from the browser must send `X-Keel-Request: 1` (`web/src/api.js` does this). Agent endpoints under `/api/agent/` are exempt.
- Sessions are the `keel_session` cookie.

## Running locally

```sh
export GOTOOLCHAIN=local
make                                   # web/dist, dist/keel-agent-linux-{amd64,arm64}, dist/keel-panel
go run ./panel init --env-file .keel-dev.env   # once; the panel refuses to start without KEEL_SECRET_KEY
set -a; . ./.keel-dev.env; set +a
KEEL_DATABASE_URL=postgres://keel:keel@localhost:5432/keel \
KEEL_PUBLIC_URL=http://localhost:8080 go run ./panel     # run from repo root
cd web && npm run dev                  # :5173, proxies /api, /install.sh, /downloads to :8080
```

Agent dev loop on Linux, without root (token from **Add server** in the UI):

```sh
go run ./agent register --panel http://localhost:8080 --token <TOKEN> --config ./.agent-dev.json
go run ./agent run --config ./.agent-dev.json
```

Never commit `.agent-dev.json`; it holds the agent secret. `.keel-dev.env` holds the panel's secret key and is gitignored.

## Checks (run before calling work done)

```sh
GOTOOLCHAIN=local KEEL_TEST_DATABASE_URL=postgres://keel:keel@localhost:5432/keel_test make test
gofmt -l .                             # must print nothing
cd web && npm run build                # the only frontend check; there is no JS test runner or linter
```

API and store tests skip without `KEEL_TEST_DATABASE_URL`; the agent's S3 tests skip without `KEEL_TEST_S3_ENDPOINT`, `_BUCKET`, `_ACCESS_KEY` and `_SECRET_KEY` (`scripts/lxc-dev.sh s3` prints them). Each test creates and drops its own `keel_test_<timestamp>` schema.

## Git workflow

- One feature branch and PR per plan step, each leaving `main` working. Update README "What works today" when a step adds something users can do.
- PRs are squash-merged. Don't force-push; to update a branch, merge `main` into it.
- Ask Ariful before starting a new milestone. A merged PR is not a go-ahead for the next one.

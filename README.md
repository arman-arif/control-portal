# Keel

Keel is a self-hosted control panel for your servers: Ploi-style deployments, Cloudways-style managed hosting and aaPanel-style server tools in one place. See [docs/SPEC.md](docs/SPEC.md) for the full blueprint.

## What works today (v1 and milestones 4 and 5)

- Create the owner account and log in
- Add a server and get a one-line install command
- The Keel agent installs itself as a systemd service and connects back to the panel
- Server list with online/offline status
- Live CPU, memory, disk, load and uptime for each server
- Start, stop and restart common services (nginx, MySQL, PHP-FPM, Redis and others)
- Jobs: longer server tasks are queued, run one at a time per server, and show their output live, with a history
- Agents can pin the panel's TLS certificate, so they only ever connect to your panel
- Web stack: see what is installed and install Nginx, PHP 7.4 to 8.5 (several side by side), MySQL or MariaDB, Redis, Node.js 22/24/26, Certbot and Composer from the server's Stack tab, with live output
- Sites: create a PHP site with its own system user, PHP-FPM pool and Nginx config; change its PHP version, aliases and web directory; delete it, optionally with its files
- HTTPS: get a free Let's Encrypt certificate for a site in one click; HTTP redirects to HTTPS, new aliases are added to the certificate, and Certbot renews it automatically
- Databases: create MySQL/MariaDB databases and users, choose which databases each user may use, and show or change a user's password (stored encrypted in the panel)
- Deploys: deploy a site from GitHub (a private repository through the site's own deploy key, or a public one) by hand or on every push through a signed webhook; an editable deploy script runs as the site user, with live logs and a history
- GitHub App (optional): create one for your account or organization from Settings, then let sites deploy private repositories through it with short-lived tokens and a single webhook
- GitLab and Bitbucket: deploy from gitlab.com, bitbucket.org or your own GitLab the same way, with the site's deploy key or a public https address, and on every push through each host's own webhook (GitLab's secret token, Bitbucket's signed requests). For a host Keel has no SSH keys for, it shows the keys the server sees and you confirm their fingerprints once
- Connect gitlab.com or Bitbucket (optional): register an OAuth application there, paste its id and secret under Settings, and approve the connection. A site's Deployments tab then lets you pick a repository from a list, and one button adds the site's deploy key and webhook to it. Deploys still use the site's own key
- Debian 12 and 13 servers work like Ubuntu ones: the same stack, sites, HTTPS, workers and one-click installs. Debian has no MySQL package, so the Stack tab offers MariaDB there. Servers Keel creates at a cloud provider are Ubuntu
- Cloud servers (DigitalOcean, Hetzner Cloud, Vultr, AWS EC2): save an API token (for AWS, an IAM access key) under Settings → Cloud accounts, and Add server can create the machine too: pick a region, size and Ubuntu version, and it installs the Keel agent on first boot and links itself. Removing such a server asks whether to also destroy it at the provider, which takes the server's name typed out
- Environment: edit a site's `.env` file from its page; it is read from and saved straight to the server, and Keel keeps no copy
- Backups: back up a site (its folder, `.env` included, and the databases you choose for it) or a single database on demand. Backups are kept on the server in `/var/backups/keel`, readable only by root, so they share the site's disk (a backup only starts if there is room for it), or in S3-compatible storage (Amazon S3, R2, B2, Wasabi, MinIO…) added on the Settings page with a test button; its secret key is stored encrypted and only sent to a server with a backup job, and Keel doesn't encrypt backups, so keep the bucket private and use HTTPS (with plain HTTP, `.env` files and dumps cross the network unencrypted). Backups in storage outlive their server: after a server is removed they stay listed under the storage on the Settings page and can be deleted there. Restores go onto the server a backup came from. A file in the site folder that the site user can't read fails the backup, with the file named in the error. Backups of deleted sites and databases stay listed on the server's Backups tab until you delete them
- Restore: put a backup back from its row, choosing the site's files (optionally keeping the current `.env`) and each database, after typing the site's domain or the database's name. Files newer than the backup are removed and each database is emptied and reloaded. The backup's checksums are checked first, so a damaged backup changes nothing; the site folder is only swapped once the files have unpacked; and a copy of each database is kept until it has loaded, so a failed load puts it back. A restore needs room for a second copy of the site and of each database. Files of a deleted site go back once a site with that domain exists again on the server
- Scheduled backups: back up a site or a database daily or weekly at a chosen hour, on the server or in backup storage, keeping the newest few; older scheduled backups are deleted after each new one, while backups made with Back up now are never deleted. A server that is offline at the time is skipped until the next slot, and a panel that was down makes one catch-up backup, not one per missed slot
- Staging: make a staging copy of a site on the same server (default `staging.<domain>`) from a fresh backup, with a copy of each of its backup databases (`<name>_stg`) and a database user of its own; only `DB_DATABASE`, `DB_USERNAME` and `DB_PASSWORD` in the copy's `.env` are changed. Push staging to live by choosing its files and/or each database; live's `.env` is always kept, and live is backed up first (the push doesn't happen if that backup fails), so a push can be undone with Restore
- Email: set the SMTP server Keel sends alerts through on the Settings page (STARTTLS, TLS or, without a password, no encryption), with a test email; the password is stored encrypted
- Alerts by email, each one switchable under Settings, Email: a server offline for more than 5 minutes, a disk more than 90% full, a load above twice the CPUs over 15 minutes, and a site certificate expiring within 14 days (Certbot renews at 30, so it means renewal is failing). One email when a problem starts and one when it's resolved (disk below 85%, load below 1.5 × CPUs), remembered across panel restarts; after a restart, agents get 5 minutes to reconnect before anyone is told they're offline
- Cron jobs: add, edit, disable, delete and run now (with live output) from the server's Cron tab, as a site's user or, with root tools on, as root. Keel writes its own files in `/etc/cron.d` (one per user) and leaves users' own crontabs alone; a change is saved only once the server has written it
- Firewall: the server's Firewall tab shows UFW (and installs it if missing) with every rule, including ones made by hand: turn it on or off, set the default for incoming connections, add allow/limit/deny/reject rules for a port, range or list, optionally from one address or network, with a comment, and delete any rule. SSH can't be closed from Keel: turning the firewall on adds a rule for the SSH port if there is none, and a change that would remove the last rule allowing it, or deny it from anywhere, is refused
- Database browser: **Browse** on a database lists its tables (estimated rows, size), shows rows 100 at a time sorted by any column, with each table's structure, and edits, inserts and deletes rows of tables with a primary key (binary values as 0x hex, NULL as a checkbox). The SQL tab runs any SQL in that database as the database server's root user: statements run in order until one fails, at most 30 seconds each, and results show at most 1000 rows. The mysql client's own commands (`\!`, `system`, `source`) and `LOAD DATA LOCAL` are turned off, so the SQL tab can't reach the server's shell or files. Changes are listed in the server's jobs by table and operation, never with values or SQL
- File manager: a site's Files tab (and the server's, for any of its sites) browses the site's home folder as the site's own user, so it can reach only what that user can. Open and save text files up to 1 MB, upload files up to 512 MB, download, make folders, rename or move, change permissions and delete. With root tools on, the server's Files tab can also browse the whole server as root. Changes are listed in the server's jobs by path, never with their contents
- Users and SSH keys: the server's Users tab lists root and every user with a uid of 1000 or more, with their SSH keys (type, fingerprint, comment). Add or remove keys of a site's user at any time; its first key gives it a login shell (SSH and SFTP in its own home) and removing its last key takes it away. With root tools on, manage the keys of root and any other user, and create users (key login only, optionally with passwordless sudo, checked with `visudo`); only users Keel created can be deleted or have their sudo changed
- Workers: a site's Workers tab keeps long-running commands going (queue workers, schedulers) under Supervisor, as the site's user, with presets for Laravel queue, Horizon and scheduler. Each worker has a command, an optional folder inside the site, 1 to 16 processes and a time to finish work when stopping. You see each process's state, read its recent output, and restart, stop, start, edit or delete it. Supervisor is installed from the server's Stack tab
- Site types: besides PHP, a site can be static (files only, with `/about` finding `about.html` and your own `404.html`), or a Node.js or Python app. An app gets a port of its own on the server (shown on the site page, and given to workers and the deploy script as `$KEEL_PORT`); Nginx passes requests to it, WebSockets included, and serves files from the web directory itself if you set one. A site's type is chosen when it is created
- Node.js apps: on a Node.js site's App & workers tab you set the start command (presets for Next.js, Nest.js, Nuxt and `npm start`). Keel keeps it running under Supervisor as the site's user with `PORT`, `HOST=127.0.0.1` and `NODE_ENV=production`, shows its state and output, and restarts it after every deploy. The default deploy script runs `npm ci` (or `npm install`) and the `build` script if there is one. Node.js and Supervisor are installed from the server's Stack tab
- Python apps: install Python from the Stack tab, and each Python site gets its own environment (`~/venv`, also `$KEEL_VENV`), first on `PATH` for the app, workers and deploys. Set the start command on the App & workers tab (presets for Django and Flask with gunicorn, FastAPI with uvicorn). The default deploy script installs `requirements.txt`
- One-click WordPress: in the new-site form, choose to start a PHP site with WordPress. Keel downloads the latest release from wordpress.org and checks its published checksum, makes a database and a database user for it, unpacks it as the site's user and writes `wp-config.php` with fresh keys. Open the site straight away to make the admin account. The database is part of the site's backups
- One-click PHP frameworks: start a PHP site with Laravel, Symfony or CodeIgniter 4. Keel runs `composer create-project` as the site's user and sets the project up for production: Laravel gets a database and a database user, `.env` pointed at them, and its migrations run; Symfony gets `APP_ENV=prod` in `.env.local`; CodeIgniter gets a production `.env` with the site address. Composer is installed from the Stack tab
- One-click starters for the other site types: Next.js, Nest.js and Nuxt (made by each framework's own generator, built, and started), Django (a project named `config` with `DEBUG` off, this domain allowed, migrations run and static files collected into `public/static`), Flask and FastAPI (a small app with its `requirements.txt`), and a static starter page. Keel starts the app on the site's port; Supervisor must be installed
- Teams: Settings → Team lets the owner invite people by email (or a copy link, good once for 7 days) as admin (everything but the team), developer (sites, deploys, databases, site files, backups, site cron) or viewer (sees everything except .env files, file contents and data; changes nothing). Each person has their own login and two-factor; the owner changes roles and removes members. A developer or viewer can be limited to chosen servers, at the invite or later: they see and act on only those servers and what is on them, and anything else answers as not found. The owner can require two-factor login for everyone: a person without it can only set it up after logging in. The panel checks the role on every request, and the audit log shows who did what
- Two-factor login: Settings → Security adds passkeys (this device's fingerprint, face or PIN, a phone, or a security key; they need the panel on HTTPS at a domain name, `KEEL_PUBLIC_URL`), an authenticator app (QR code or key, confirmed with a code), email codes (sent to the login address through the account's email settings), or any mix. Turning on the first method gives 10 one-time recovery codes, shown once. Logging in then asks for a second step after the password; an app code can't be used twice, an emailed code works for 10 minutes, a passkey whose counter goes back is refused, and a login ends after 5 wrong tries. New recovery codes and turning a method off need the password; turning the last one off deletes the recovery codes
- Audit log: Settings → Audit log lists every change made in Keel (who, what, when, from which IP, and whether it was done or refused), logins, failed logins and logouts, and views of secrets (a site's .env, file contents, table rows), newest first, filterable by person. Request bodies are never recorded. Entries are kept for a year. Jobs show who started them
- Root tools: a per-server switch on the Overview, off by default, turned on by typing the server's name. While it is on, anyone who can log in to Keel can run commands as root on that server (root cron jobs, SSH keys of root and other users, new users with sudo, the whole server in the file manager); turning it off removes root's cron jobs from the server and keeps them in the panel, paused

### Not yet tried against the real service

These parts are built and tested against stand-ins, but need accounts, keys or money to try for real, so expect to be the first:

- Connecting gitlab.com or Bitbucket by OAuth, and Keel adding a deploy key and webhook there. Bitbucket is the likelier one to need a fix.
- Creating a server at DigitalOcean, Hetzner Cloud, Vultr or AWS, its first boot linking itself, and destroying it. Start with the smallest size, and check the provider's own console after a destroy.
- A push webhook sent by real GitLab or Bitbucket.

If one of them fails, the message from the provider is shown as it came; please report it with that text.

## Layout

```
panel/     Go: API server, database migrations, agent hub, job runner, clients for GitHub, git hosts and cloud providers
agent/     Go: the agent that runs on each managed server
protocol/  Go: messages shared by the panel and the agent, and the checks both sides apply
web/       React (plain JavaScript) + Tailwind front end
scripts/   Local test environment (LXC containers, Pebble)
docs/      Blueprint and design notes
```

## Running the panel locally

You need Go 1.24+, Node 20+ and PostgreSQL.

```sh
createdb keel
make            # builds web/dist, dist/keel-agent-linux-*, dist/keel-panel

./dist/keel-panel init --env-file .keel-dev.env   # once: creates the secret key
set -a; . ./.keel-dev.env; set +a

KEEL_DATABASE_URL=postgres://localhost/keel \
KEEL_PUBLIC_URL=http://localhost:8080 \
./dist/keel-panel
```

Open http://localhost:8080 and create the owner account. The first account becomes the owner; after that sign-up is closed unless you set `KEEL_ALLOW_SIGNUP=true`.

For front-end work, run the panel as above and `npm run dev` in `web/`. Vite proxies API calls to the panel.

### Panel settings

| Variable | Default | Meaning |
|---|---|---|
| `KEEL_DATABASE_URL` | (required) | PostgreSQL connection string |
| `KEEL_SECRET_KEY` | (required) | Key that encrypts secrets stored in the database: 32 bytes, base64. Create it with `keel-panel init`. |
| `KEEL_PUBLIC_URL` | `http://localhost:8080` | Address servers and browsers use to reach the panel. Use `https://` in production. |
| `KEEL_LISTEN` | `:8080` | Address the panel listens on |
| `KEEL_WEB_DIR` | `web/dist` | Built web app |
| `KEEL_AGENT_DIR` | `dist` | Folder with `keel-agent-linux-amd64` and `keel-agent-linux-arm64` |
| `KEEL_ALLOW_SIGNUP` | `false` | Allow more accounts after the owner |
| `KEEL_TRUST_PROXY` | `false` | Read the client IP from `X-Forwarded-For` when behind a reverse proxy |
| `KEEL_TLS_FINGERPRINT` | (none) | Fingerprint of the panel's TLS certificate for new agents to pin. See [Pinning the panel's certificate](#pinning-the-panels-certificate). |
| `KEEL_ACME_SERVER` | (Let's Encrypt) | ACME directory URL for site certificates. Set it only for testing, e.g. Let's Encrypt staging or a local Pebble. |

### Secret key

The panel won't start without `KEEL_SECRET_KEY`. On a production panel, run this once as root:

```sh
keel-panel init     # writes the key to /etc/keel/panel.env, readable only by root
```

Then load that file with `EnvironmentFile=/etc/keel/panel.env` in the panel's systemd unit. Use `--env-file PATH` to write somewhere else. Running `init` again never replaces a key the file already has.

**Back the key up separately from your database backups.** Secrets encrypted with it can't be recovered without it.

## Deploying from GitHub

Each site deploys one branch of a GitHub repository, from its **Deployments** tab. There are three ways in:

- **Deploy key** (SSH address, e.g. `git@github.com:acme/shop.git`): the server makes a key for the site, which you add as a read-only deploy key in the repository's settings.
- **Public repository** (`https://github.com/acme/shop`): no key needed.
- **GitHub App**: create one under **Settings**, install it on your repositories, then pick a repository from the list. Keel gets a read-only token for that one repository at each deploy, so there are no keys to manage.

To deploy on every push, add the site's webhook URL and secret in the repository's webhook settings. A GitHub App has one webhook for all its repositories, set up for you. Either way, GitHub must be able to reach the panel at `KEEL_PUBLIC_URL`.

GitLab and Bitbucket work the same way with a deploy key or a public https address: give the address as `git@gitlab.com:group/project.git` or `git@bitbucket.org:workspace/repo.git`. The Deployments tab then shows where to add the key and the webhook on that host. For your own GitLab (any other host name), Keel asks the server for the host's SSH keys and shows their fingerprints; compare them with **Help → Instance configuration** on your GitLab before you trust them. Other self-hosted git servers work for deploys by hand, but their webhooks must speak GitLab's format.

To skip pasting keys and webhooks, connect the host under **Settings → GitLab and Bitbucket**. Keel shows the callback address to register: on gitlab.com an application with the `api` scope, on Bitbucket an OAuth consumer with Repositories: Admin and Webhooks: Read and write. After you approve, pick the repository on the site's Deployments tab and press **Add key and webhook**. Keel keeps the application's secret and the tokens sealed with `KEEL_SECRET_KEY`, uses them only from the panel, and never sends them to a server. This works with gitlab.com and bitbucket.org, not with a self-hosted GitLab.

A deploy checks out the branch in the site folder as the site's own user, leaving untracked files such as `.env` alone, then runs the site's deploy script with `bash -e`. The default script runs `composer install` and, for Laravel, `artisan migrate` and `optimize`; install Composer from the Stack tab first. PHP picks up the new code without a reload.

## Linking a server

In the panel, click **Add server**, then run the command it shows on a fresh Ubuntu 22.04/24.04 or Debian 12/13 server as root (on Debian without `sudo`, leave that word out). The script stops on any other system:

```sh
curl -fsSL https://panel.example.com/install.sh | sudo bash -s -- <token>
```

The token works once and expires after an hour. The agent connects out to the panel over a WebSocket, so the server does not need any extra inbound port.

To update a server's agent after you update the panel, fetch the new one from your panel and restart it (use `arm64` on ARM servers):

```sh
curl -fsSL https://panel.example.com/downloads/keel-agent-linux-amd64 -o /tmp/keel-agent
sudo install -m 0755 /tmp/keel-agent /usr/local/bin/keel-agent
sudo systemctl restart keel-agent
```

Servers linked before December 2026 need this once: they used the ondrej/php PPA, which is deprecated and now makes `apt-get update` fail. The new agent moves PHP to packages.sury.org at the next stack install or **Refresh package lists**. Backups, restore and staging also need an agent from this update, and so do the server tools (cron jobs, firewall, users and SSH keys, files, database browser): an older one refuses those jobs, and the panel says to update the agent. Alerts and scheduling run in the panel and work with any agent.

## Pinning the panel's certificate

With a pin, an agent connects only to a panel presenting that certificate, on top of the usual check against trusted CAs. This protects agents if a CA ever issues a certificate for your panel's domain to someone else. It only applies when `KEEL_PUBLIC_URL` is `https://`. The panel doesn't terminate TLS itself, so you tell it the fingerprint of the certificate your reverse proxy serves:

```sh
keel-panel fingerprint https://panel.example.com
# KEEL_TLS_FINGERPRINT=spki-sha256:...
```

Add that line to the panel's env file and restart the panel. Servers linked after that pin it automatically. To pin a server that is already linked, run `keel-agent repin` on it, as shown below. Without the setting, agents still check the certificate against trusted CAs, and the panel logs a warning at startup.

**Keep the same private key when your certificate renews.** The default fingerprint covers the certificate's public key, so it survives a renewal only if the key stays the same. Certbot creates a new key at each renewal unless you tell it not to, so renew with `certbot renew --reuse-key`. If you use `keel-panel fingerprint --cert`, the pin covers the whole certificate and changes at every renewal.

If the key does change, agents refuse to connect and show as offline until you re-pin them. Update `KEEL_TLS_FINGERPRINT` on the panel, then run this on each server:

```sh
sudo keel-agent repin --fingerprint spki-sha256:...
sudo systemctl restart keel-agent
```

`repin` won't save a fingerprint that the panel isn't presenting. Get the new value from your own copy of the certificate if you suspect the connection is being intercepted, since that's exactly what the pin guards against.

## Local test servers (LXC)

`scripts/lxc-dev.sh` runs PostgreSQL and four stand-in VPSes (Ubuntu 24.04 and 22.04, Debian 12 and 13, with systemd) as unprivileged LXC containers, so you can link real servers without a cloud account. The script header lists the one-time LXC setup.

```sh
scripts/lxc-dev.sh up                    # create/start keel-db and keel-vps-{noble,jammy,bookworm,trixie}
eval "$(scripts/lxc-dev.sh env)"         # KEEL_DATABASE_URL, KEEL_TEST_DATABASE_URL, KEEL_PUBLIC_URL
./dist/keel-panel init --env-file .keel-dev.env   # once: creates the secret key
set -a; . ./.keel-dev.env; set +a
./dist/keel-panel
scripts/lxc-dev.sh link keel-vps-noble '<install command from Add server>'
scripts/lxc-dev.sh reset                 # destroy the VPS containers (keeps keel-db)

# HTTPS without real DNS: Pebble stands in for Let's Encrypt
scripts/lxc-dev.sh pebble                # create keel-pebble; VPSes trust its endpoint
eval "$(scripts/lxc-dev.sh env)"         # now also sets KEEL_ACME_SERVER; restart the panel
scripts/lxc-dev.sh acme-host keel-vps-noble shop.keel.test www.shop.keel.test

# S3-compatible backup storage: versitygw serves a folder over S3
scripts/lxc-dev.sh s3                    # create keel-s3; prints what to enter under Settings, Backup storage

# Email: Mailpit keeps everything Keel sends, readable in a browser
scripts/lxc-dev.sh mail                  # create keel-mail; prints what to enter under Settings, Email
```

Pebble validates challenges for real against the VPS, but its certificates come from a throwaway root, so use `curl -k --resolve shop.keel.test:443:<VPS IP>` to look at a site. `certbot renew --dry-run` on a VPS always asks Let's Encrypt's staging server, which can't reach `.test` names, so it fails there; real renewals use Pebble. Inside containers, CPU, load and disk show the host's figures. Any local or Docker PostgreSQL works just as well for the panel.

## Tests

```sh
make test
# also run the API tests against a real database:
KEEL_TEST_DATABASE_URL=postgres://localhost/keel_test make test
# and the agent's S3 tests against a bucket (scripts/lxc-dev.sh s3 makes one):
KEEL_TEST_S3_ENDPOINT=10.0.3.65:7070 KEEL_TEST_S3_BUCKET=keel-backups \
KEEL_TEST_S3_ACCESS_KEY=keel KEEL_TEST_S3_SECRET_KEY=keel-dev-secret make test
```

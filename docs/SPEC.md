# Keel: Product Blueprint

Status: agreed
Last updated: 2026-10-16

## 1. What we are building

Keel is a web panel for running servers and the websites on them. It brings together three products people already know:

| Inspiration | What we take from it |
|---|---|
| **Ploi** | Smooth app deployment: connect a Git repo, push code, the site updates itself. |
| **Cloudways** | Managed hosting: backups, staging copies, monitoring and alerts handled for you. |
| **aaPanel** | Full server control: files, databases, cron, firewall, services, all from the browser. |

The promise to the user: *point the panel at a fresh server, and from then on you never need to SSH in unless you want to.*

## 2. Who it is for

- **Developers and small agencies** who run their own VPS servers (DigitalOcean, Hetzner, Vultr, AWS, etc.) and host several sites or apps.
- One account can manage many servers. Teams with roles come after the first version.

## 3. How the pieces fit together

```
   Browser (React + Tailwind)
            │  HTTPS / JSON + WebSocket
            ▼
   ┌───────────────────┐        ┌──────────────┐
   │   Panel (Go API)  │◀──────▶│  PostgreSQL  │
   │  users, servers,  │        └──────────────┘
   │  sites, jobs      │
   └───────────────────┘
            ▲  secure WebSocket (agent dials out)
   ┌────────┴────────┬─────────────────┐
   ▼                 ▼                 ▼
 Agent (Go)       Agent (Go)        Agent (Go)
 Server A         Server B          Server C
```

**Panel.** One Go service that serves the API, keeps the database, and sends work to servers. It runs on its own machine, separate from the servers it manages.

**Agent.** A small Go program installed on every managed server. It reports health stats and carries out jobs the panel sends (install software, create a site, run a deploy, and so on). The agent **connects out** to the panel, so managed servers do not need to open any extra inbound port.

**Web app.** A React single-page app styled with Tailwind CSS. Every component is built in-house; no component libraries (no shadcn, MUI, etc.).

### Key decisions

| Topic | Decision | Reason |
|---|---|---|
| Panel ↔ server link | Agent opens a TLS WebSocket to the panel and keeps it open | Works behind firewalls/NAT, real-time stats, no SSH keys stored in the panel |
| Linking a server | One-line install command with a one-time token | Same experience as Ploi; token is swapped for a long-lived agent credential |
| Jobs | Panel sends named, typed jobs; agent streams logs back | Makes every action auditable and its output visible live in the browser |
| Agent safety | Agent only runs actions from a fixed list, never arbitrary shell from the panel (except explicit deploy scripts the user writes) | Limits damage if the panel is ever compromised |
| Database | PostgreSQL | Reliable, good for multi-user, easy to host |
| Supported servers (v1) | Ubuntu 22.04 and 24.04 LTS | Covers most VPS users; other distros later |
| Web stack on servers | Nginx, PHP-FPM (multiple versions), MySQL/MariaDB, Redis, Node.js, Let's Encrypt | What Ploi and Cloudways users expect |

## 4. Features and release order

Each milestone matches a step in the agreed plan. "v1" means the first usable release (end of milestone 3).

**Status (December 2026):** milestones 1 to 3 are done, so v1 is complete. Milestone 4 is done: backups (on demand or scheduled, on the server or in S3-compatible storage), restore, staging, email settings and alerts, then the server tools: a per-server root tools switch, cron jobs, the firewall (UFW), users and SSH keys, a file manager and a database browser.

### Milestone 1: Blueprint (this document) (done)
Agree on scope and architecture.

### Milestone 2: Link a server (done)
- Sign up, log in, log out (email + password, sessions)
- Add server: panel shows a one-line install command
- Agent installs itself as a system service and connects back
- Server list with online/offline status
- Server dashboard: CPU, memory, disk, load, uptime, live graphs
- List of system services (nginx, mysql, etc.) with start / stop / restart

### Milestone 3: Websites and deployments (the Ploi part) (done)
- Install the web stack from the panel (pick PHP versions, database engine)
- Create a site: domain, web root, PHP version, Nginx config generated for you
- Free SSL with Let's Encrypt, auto-renewal
- Connect GitHub; deploy a branch on push via webhook
- Editable deploy script with live log output and deploy history
- Environment file (`.env`) editor
- Create databases and database users

**This is v1.**

### Milestone 4: Hosting and power tools (the Cloudways and aaPanel parts)
Hosting (done, December 2026):
- Scheduled backups of files and databases (local + S3-compatible storage), one-click restore
- Staging copy of a site, push staging to live
- Monitoring alerts (server offline, disk nearly full, high load, SSL expiring) by email

Server tools (done, December 2026):
- Root tools: a per-server switch, off by default, for everything that acts as root
- Cron job manager (site users; root with root tools)
- Firewall rules (UFW), with a guard that keeps SSH open
- Server user and SSH key management
- File manager (browse, upload, download, edit, permissions)
- Database browser (tables, rows, row edits, SQL)

### Later (not scheduled)
- Teams, roles and audit log
- Provision servers directly via cloud provider APIs (DigitalOcean, Hetzner, AWS)
- GitLab / Bitbucket
- Queue workers and daemons (Supervisor)
- One-click apps (WordPress, Laravel, Node apps)
- Two-factor login
- Debian / other distro support

## 5. Security basics

- All traffic over TLS in production. Agents can pin the panel's certificate (by public key by default), set with `KEEL_TLS_FINGERPRINT` and passed to them at install.
- Install tokens are single-use and expire after 1 hour.
- Secrets the panel must keep (database passwords, webhook secrets, the GitHub App's private key) are encrypted at rest with `KEEL_SECRET_KEY`, which `keel-panel init` creates. The panel won't start without it.
- Some secrets never reach the panel: a site's `.env` is read and saved on the server only, and deploy keys' private halves stay on the server. Job history never holds secrets; they are added only when a job is sent.
- The agent runs only fixed, typed actions with values checked on both sides. Each site has its own system user, PHP-FPM pool and home folder; deploy scripts, git and `.env` access run as that user, never as root.
- Config changes are tested before they take effect (`nginx -t`, `php-fpm --test`) and rolled back if rejected.
- Webhooks are trusted only with a valid GitHub signature.
- Rate limits and lockout on login.

## 6. Repository layout

```
control-portal/
├── panel/     Go: API server, database migrations, job runner, GitHub App client
├── agent/     Go: server agent (the installer script is served by the panel)
├── protocol/  Go: messages and validation shared by panel and agent
├── web/       React (plain JavaScript) + Tailwind (Vite) front end
├── scripts/   Local test environment (LXC containers, Pebble)
├── docs/      This spec and later design notes
└── README.md
```

Panel and agent share message types and input checks through the `protocol` package, so the protocol stays in sync and both sides refuse the same bad values.

## 7. Decisions

1. **Web app language**: plain JavaScript, no TypeScript.
2. **Hosting the panel**: designed for self-hosting first; keep multi-tenant (offering it as a hosted service) possible later.
3. **Product name**: **Keel**. A keel is the backbone that keeps a ship steady. Binaries and services use the `keel-` prefix (`keel-panel`, `keel-agent`). The repository keeps its current name for now.

Milestone 3 (October and November 2026):

4. **GitHub**: each site deploys through its own deploy key and webhook, or through an optional GitHub App per account, which issues a short-lived read-only token per deploy. Public repositories also work over HTTPS without a key. GitLab and Bitbucket come later.
5. **`.env`**: lives on the server only. The editor reads and writes it through the agent, as the site user; the panel stores no copy, so editing needs the server online.
6. **Database passwords**: generated by the panel, stored encrypted, and can be shown again.
7. **Secret key**: `keel-panel init` writes `KEEL_SECRET_KEY` to the panel's env file; the panel refuses to start without a valid one.
8. **Certificate pinning**: the panel runs behind a proxy and can't see its own certificate, so the fingerprint is set explicitly (`keel-panel fingerprint` prints it). Pins cover the public key by default, which survives renewals that keep the key (`certbot renew --reuse-key`).
9. **Deploys need no sudo**: PHP-FPM isn't reloaded after a deploy; OPcache picks up changed files. The deploy script runs as the site user with `php` set to the site's version.
10. **Versions offered**: PHP 7.4 to 8.5 (packages.sury.org, see 12) and Node.js 22, 24 and 26 (NodeSource), the release lines still supported upstream; the plan's Node 18 and 20 had reached end of life.
11. **Testing**: unprivileged LXC containers stand in for VPSes and run PostgreSQL, and Pebble stands in for Let's Encrypt (`scripts/lxc-dev.sh`). Any PostgreSQL, including Docker, works for the panel.
12. **PHP repository** (December 2026): PHP comes from packages.sury.org, set up as its README does (the `debsuryorg-archive-keyring` package and `/etc/apt/sources.list.d/php.sources`). The ondrej/php PPA stopped getting builds on 2026-11-20 and changed its Release label, which makes `apt-get update` fail, so every stack install and package refresh first replaces the PPA on servers that still list it.

Milestone 4 (December 2026):

13. **Order**: hosting first (backups, staging, alerts), then the server tools.
14. **Backups are Keel's own archives**: per backup a `files.tar.gz` of the site folder, a gzipped `mysqldump` per database, and a `manifest.json` with each file's size and SHA-256, written last. `tar` runs as the site user, so it reads only what the site can; dumps run as database root over the socket. Not restic: plain files that can be inspected and restored by hand.
15. **What a backup holds**: either a site (its folder, `.env` included, plus the databases chosen for it, possibly none) or one database on its own. Backup jobs point at their backup, not at the site or database, so a failed backup never marks a site or database as failed.
16. **Where**: on the server in `/var/backups/keel` (root only, outside every site's home), or in an S3-compatible bucket set up per account (`storage_destinations`, secret key sealed and added only when a job is sent), through `minio-go` v7.0.98, the last release that builds on Go 1.24. A local backup first checks there is room for the uncompressed size plus 256 MB. S3 uploads stream in 16 MiB parts, two at a time (about 50 MB of agent memory). MinIO no longer publishes binaries, so the LXC setup tests against versitygw. Backups in a bucket outlive their server (`backups.server_id` becomes NULL; local backups are removed with the server) and the panel deletes them from the bucket itself. Restoring onto another server is not built yet.
17. **No encryption by Keel**: archives are plain, so storage buckets must be private (server-side encryption can be switched on in the bucket).
18. **Email** goes through the SMTP server set on the Settings page (`smtp_settings`, password sealed), sent by `panel/mail` on the standard library: STARTTLS or TLS with certificate checks, or no encryption only without a password. The Mailpit LXC container (`scripts/lxc-dev.sh mail`) catches it in development.
19. **Restore** replaces what is chosen (the site's files, each database) with the backup's state. Dump checksums are checked before any database is dropped; the archive is unpacked as the site user into `<site>.keel-restore` and checked while it streams, and only then swapped with the site folder. Before a database is dropped it is dumped to `/var/backups/keel/.before-restore`, and loaded back if the restore's load fails. Leftover folders are removed by the agent as root. Restores and backups don't change a site's status.
20. **Schedules**: one per site or database, daily or weekly at a UTC hour, with a storage and a number to keep. The panel checks every minute; a schedule runs once for its latest slot it hasn't run for and that came after it was set, so a panel that was down catches up with one backup. The slot is taken before the backup starts, so a server that is offline or busy is skipped until the next slot. Retention deletes only scheduled backups beyond the number to keep, in the same storage, after a scheduled backup succeeds.
21. **Staging**: a staging copy is a site on the same server (`sites.staging_of`), made by a queued chain: create the site, its `<name>_stg` databases and a `stg<id>` user, back up live, restore that backup into the copy with its `.env` database lines rewritten (the password added only when the job is sent and passed in the environment, never on a command line). Push to live backs up live and staging, then restores staging's backup onto live, keeping live's `.env`. A restore that needs those backups checks in `Prepare` that they succeeded. Copy and push jobs aren't tied to a site, so a refused push never marks live as failed; the staging site shows its latest one (`sites.staging_job_id`).
22. **Alerts** are checked every minute by `API.RunAlerts` from what the panel knows: the hub's live state (latest stats, inventory, online) and `servers.last_seen_at`. Load uses the agent's own 15-minute average rather than panel history, which is short and lost on restart. An alert is emailed once when it starts and once when it ends; `alert_states` holds the open ones, written only after the email was sent (a failed send is retried next minute). Disk and load clear below a lower mark to avoid flapping. Offline time counts from the later of last seen and panel start. Nothing but offline is judged while a server is offline; an open alert whose kind is turned off, or whose certificate is gone, closes without an email; no email settings means no alerts.

Milestone 4 server tools (December 2026). Ariful chose the powerful options knowing that a panel login can then reach root; the guards below are what keeps that deliberate.

23. **Root tools** are a per-server switch (`servers.root_tools`), off by default and turned on by typing the server's name. It gates root cron jobs, the SSH keys of root and of users that aren't a site's, new users with sudo, and the file manager's whole-server view. Turning it off removes root's cron file and keeps those jobs in the panel, paused.
24. **Cron jobs** are Keel's files in `/etc/cron.d` (`keel-<user>`), one per user, rewritten whole from the panel (`cron.sync`, direct) under a per-server advisory lock. Each line runs in the user's home folder with `MAILTO=""`; `%` is escaped so commands read as in a shell. "Run now" is a queued `cron.run` as that user.
25. **Firewall**: Keel owns all of UFW, reading its rules from `ufw show added` and the defaults file and changing them with `ufw` itself. Changes that would cut off SSH are refused (the ports come from `sshd -T`): adding a rule that blocks SSH from anywhere, and, while UFW is active, deleting a rule or changing the default policy when that would leave SSH blocked. Enabling UFW first adds an SSH rule. Installing UFW is a queued job.
26. **Users and SSH keys**: the list is root and every user with a uid of 1000 or more. A site's user can always get keys: its first key gives it `/bin/bash`, its last removed key gives back `nologin`. Keys are read without following links at `.ssh` or `authorized_keys` and written as the user. A locked account (`!`) is changed to `*` so sshd accepts keys. Users Keel creates (`server_users`) get no password, so keys only, and optional passwordless sudo in `/etc/sudoers.d/keel-<user>` (checked with `visudo -cf`). Only those users can be deleted or have sudo changed; deleting ends their processes first.
27. **File manager**: one direct `files.op` job per operation. For a site it runs in `keel-agent fileop`, started as the site's user, so the operating system decides what it can reach (a planted symlink to `/root` is refused). Paths are checked to stay in the scope on both sides. Text files up to 1 MB open in the browser; uploads (up to 512 MB) and downloads go in 512 KiB chunks under the WebSocket limit. An upload is written to a hidden temporary file that replaces the target with its last chunk.
28. **Database browser**: `db.query` runs SQL through the `mysql` client as database root, in one database Keel manages. The client runs with `--binary-mode` and `--local-infile=0`, because its own commands (`\!`, `system`) would run a shell as root and `LOAD DATA LOCAL` would read any file. The panel builds the SQL for browsing and row edits: names in backticks, values as hex literals. The SQL box runs any SQL, with a 30-second statement limit and results capped at 1000 rows per set, 16 KiB per value and 512 KiB in all.
29. **History without secrets**: every server tool change is recorded in the job history. Records hold paths, key fingerprints, tables and operations, never file contents, full keys, row values or SQL text.

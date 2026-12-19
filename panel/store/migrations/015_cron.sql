-- Root tools: root cron jobs, root file browsing, SSH keys of root and of
-- users Keel didn't make, and sudo users. Off until turned on per server.
ALTER TABLE servers ADD COLUMN root_tools BOOLEAN NOT NULL DEFAULT false;

-- Cron jobs Keel writes to /etc/cron.d/keel-<user>. A job runs as its site's
-- user, or as root when site_id is NULL. The rows are the source of truth:
-- each change rewrites that user's whole file.
CREATE TABLE cron_jobs (
    id          BIGSERIAL PRIMARY KEY,
    user_id     BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    server_id   BIGINT NOT NULL REFERENCES servers(id) ON DELETE CASCADE,
    site_id     BIGINT REFERENCES sites(id) ON DELETE CASCADE,
    schedule    TEXT NOT NULL,
    command     TEXT NOT NULL,
    description TEXT NOT NULL DEFAULT '',
    enabled     BOOLEAN NOT NULL DEFAULT true,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX cron_jobs_server ON cron_jobs(server_id);

-- The databases backed up together with a site's files. A database can be
-- chosen for more than one site.
CREATE TABLE site_backup_databases (
    site_id     BIGINT NOT NULL REFERENCES sites(id) ON DELETE CASCADE,
    database_id BIGINT NOT NULL REFERENCES databases(id) ON DELETE CASCADE,
    PRIMARY KEY (site_id, database_id)
);

-- One backup: a site's folder with its chosen databases, or one database on
-- its own. The site or database row may be gone later; label keeps its name.
-- location is the folder below the agent's backup root, and the only thing
-- the panel ever asks the agent to delete.
CREATE TABLE backups (
    id          BIGSERIAL PRIMARY KEY,
    user_id     BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    server_id   BIGINT NOT NULL REFERENCES servers(id) ON DELETE CASCADE,
    kind        TEXT NOT NULL CHECK (kind IN ('site', 'database')),
    site_id     BIGINT REFERENCES sites(id) ON DELETE SET NULL,
    database_id BIGINT REFERENCES databases(id) ON DELETE SET NULL,
    label       TEXT NOT NULL,
    databases   TEXT[] NOT NULL DEFAULT '{}',
    storage     TEXT NOT NULL DEFAULT 'local' CHECK (storage IN ('local')),
    location    TEXT NOT NULL UNIQUE,
    status      TEXT NOT NULL DEFAULT 'running' CHECK (status IN ('running', 'ready', 'failed', 'deleting')),
    size        BIGINT NOT NULL DEFAULT 0,
    manifest    JSONB,
    error       TEXT NOT NULL DEFAULT '',
    job_id      BIGINT REFERENCES jobs(id) ON DELETE SET NULL,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    finished_at TIMESTAMPTZ
);
CREATE INDEX backups_site_id_idx ON backups(site_id, id DESC);
CREATE INDEX backups_database_id_idx ON backups(database_id, id DESC);
CREATE INDEX backups_server_id_idx ON backups(server_id, id DESC);
-- At most one backup of a site or database is being made at a time.
CREATE UNIQUE INDEX backups_one_running_site_idx ON backups(site_id) WHERE status = 'running' AND site_id IS NOT NULL;
CREATE UNIQUE INDEX backups_one_running_database_idx ON backups(database_id) WHERE status = 'running' AND database_id IS NOT NULL;

-- Backup jobs point at their backup, not at the site or database, so a
-- failed backup never marks the site or database as failed.
ALTER TABLE jobs ADD COLUMN backup_id BIGINT REFERENCES backups(id) ON DELETE SET NULL;

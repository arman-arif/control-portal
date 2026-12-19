-- Workers: long-running commands of a site, kept running by Supervisor as
-- the site's user. The rows are the source of truth: each change rewrites
-- the site's whole Supervisor file. A worker that isn't enabled is left out
-- of the file, so it is stopped and stays stopped.
CREATE TABLE workers (
    id         BIGSERIAL PRIMARY KEY,
    user_id    BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    server_id  BIGINT NOT NULL REFERENCES servers(id) ON DELETE CASCADE,
    site_id    BIGINT NOT NULL REFERENCES sites(id) ON DELETE CASCADE,
    name       TEXT NOT NULL,
    command    TEXT NOT NULL,
    directory  TEXT NOT NULL DEFAULT '',
    processes  INTEGER NOT NULL DEFAULT 1,
    stop_wait  INTEGER NOT NULL DEFAULT 10,
    enabled    BOOLEAN NOT NULL DEFAULT true,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX workers_site ON workers(site_id);

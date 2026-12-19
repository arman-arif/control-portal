-- Who did what. Every change made through the API is recorded, plus logins
-- and a few sensitive reads (a site's .env, file contents, table rows).
-- Bodies are never recorded: they can hold secrets.
CREATE TABLE audit_log (
    id          BIGSERIAL PRIMARY KEY,
    account_id  BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    actor_id    BIGINT REFERENCES users(id) ON DELETE SET NULL,
    actor_email TEXT NOT NULL DEFAULT '', -- kept when the person is removed
    action      TEXT NOT NULL,            -- a route such as "POST /api/servers/{id}/sites", or auth.login
    target      JSONB NOT NULL DEFAULT '{}',
    status      INTEGER NOT NULL DEFAULT 0,
    ip          TEXT NOT NULL DEFAULT '',
    user_agent  TEXT NOT NULL DEFAULT '',
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX audit_log_account ON audit_log (account_id, id DESC);

-- The person who started a job; NULL for jobs the panel starts itself.
ALTER TABLE jobs ADD COLUMN actor_id BIGINT REFERENCES users(id) ON DELETE SET NULL;

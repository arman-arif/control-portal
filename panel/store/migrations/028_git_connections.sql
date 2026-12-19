-- Milestone 5, step 16: gitlab.com and Bitbucket connected by OAuth. The
-- account registers its own OAuth application with the provider; Keel keeps
-- the application's secret and the tokens sealed with KEEL_SECRET_KEY.
CREATE TABLE git_connections (
    user_id       BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    provider      TEXT NOT NULL CHECK (provider IN ('gitlab', 'bitbucket')),
    client_id     TEXT NOT NULL,
    client_secret BYTEA NOT NULL,
    -- NULL until the account has approved the connection.
    access_token  BYTEA,
    refresh_token BYTEA,
    expires_at    TIMESTAMPTZ,
    username      TEXT NOT NULL DEFAULT '',
    -- SHA-256 of the state of an approval in progress, and when it ends.
    state_hash    TEXT NOT NULL DEFAULT '',
    state_expires TIMESTAMPTZ,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (user_id, provider)
);

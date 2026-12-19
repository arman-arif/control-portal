-- Teams. An account is its owner's user id: servers, sites and everything
-- else stay owned by it (user_id). A member works on one owner's account
-- with a role; a user without a row here owns their own account.
CREATE TABLE team_members (
    user_id    BIGINT PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
    account_id BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    role       TEXT NOT NULL CHECK (role IN ('admin', 'developer', 'viewer')),
    invited_by BIGINT REFERENCES users(id) ON DELETE SET NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    CHECK (user_id <> account_id)
);
CREATE INDEX team_members_account ON team_members(account_id);

-- An invite is a link with a random token, kept as a hash, good for a week.
CREATE TABLE team_invites (
    id         BIGSERIAL PRIMARY KEY,
    account_id BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    email      TEXT NOT NULL,
    role       TEXT NOT NULL CHECK (role IN ('admin', 'developer', 'viewer')),
    token_hash BYTEA NOT NULL UNIQUE,
    invited_by BIGINT REFERENCES users(id) ON DELETE SET NULL,
    expires_at TIMESTAMPTZ NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX team_invites_email ON team_invites(account_id, email);

-- Two-factor login. A TOTP secret is sealed with the panel's secret key;
-- totp_pending holds a new secret until a code from it confirms the setup.
-- totp_last_step stops a code from being used twice.
ALTER TABLE users ADD COLUMN totp_secret BYTEA;
ALTER TABLE users ADD COLUMN totp_pending BYTEA;
ALTER TABLE users ADD COLUMN totp_last_step BIGINT NOT NULL DEFAULT 0;

-- One-time recovery codes, stored as SHA-256 hashes (they are random).
CREATE TABLE recovery_codes (
    id         BIGSERIAL PRIMARY KEY,
    user_id    BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    code_hash  BYTEA NOT NULL,
    used_at    TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX recovery_codes_user_idx ON recovery_codes(user_id);

-- A pending session has passed the password but not the second factor: it
-- can only finish the login, for a few minutes and a few tries.
ALTER TABLE sessions ADD COLUMN pending BOOLEAN NOT NULL DEFAULT false;
ALTER TABLE sessions ADD COLUMN attempts INTEGER NOT NULL DEFAULT 0;

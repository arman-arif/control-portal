-- Passkeys (WebAuthn credentials) as a second factor. credential is the
-- library's Credential as JSON: public key, flags and sign count, no secret.
CREATE TABLE passkeys (
    id            BIGSERIAL PRIMARY KEY,
    user_id       BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    name          TEXT NOT NULL,
    credential_id BYTEA NOT NULL UNIQUE,
    credential    JSONB NOT NULL,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    last_used_at  TIMESTAMPTZ
);
CREATE INDEX passkeys_user_idx ON passkeys(user_id);

-- The WebAuthn user handle: random, not the user id.
ALTER TABLE users ADD COLUMN webauthn_id BYTEA;
-- A ceremony in progress (challenge and its expiry, as the library keeps
-- them): adding a passkey on users, logging in on the pending session.
ALTER TABLE users ADD COLUMN webauthn_session JSONB;
ALTER TABLE sessions ADD COLUMN webauthn_session JSONB;

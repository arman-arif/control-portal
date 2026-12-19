-- Milestone 5, step 17: servers created at cloud providers. An account
-- saves a provider's API credentials, sealed with KEEL_SECRET_KEY; a server
-- made through them remembers what it is there, so Keel can show its state
-- and, when asked, destroy it.
CREATE TABLE cloud_accounts (
    id          BIGSERIAL PRIMARY KEY,
    user_id     BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    provider    TEXT NOT NULL,
    name        TEXT NOT NULL,
    credentials BYTEA NOT NULL, -- sealed JSON
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX cloud_accounts_user ON cloud_accounts(user_id);

ALTER TABLE servers ADD COLUMN cloud_account_id BIGINT REFERENCES cloud_accounts(id) ON DELETE SET NULL;
ALTER TABLE servers ADD COLUMN cloud_provider TEXT NOT NULL DEFAULT '';
ALTER TABLE servers ADD COLUMN cloud_id TEXT NOT NULL DEFAULT '';
ALTER TABLE servers ADD COLUMN cloud_region TEXT NOT NULL DEFAULT '';
ALTER TABLE servers ADD COLUMN cloud_size TEXT NOT NULL DEFAULT '';

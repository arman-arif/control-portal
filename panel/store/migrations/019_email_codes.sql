-- Email codes as a second factor. A code is kept only as a hash, with its
-- expiry and the tries made: on users while turning email codes on, on the
-- pending session during a login.
ALTER TABLE users ADD COLUMN email_2fa BOOLEAN NOT NULL DEFAULT false;
ALTER TABLE users ADD COLUMN email_code_hash BYTEA;
ALTER TABLE users ADD COLUMN email_code_expires TIMESTAMPTZ;
ALTER TABLE users ADD COLUMN email_code_attempts INTEGER NOT NULL DEFAULT 0;

ALTER TABLE sessions ADD COLUMN email_code_hash BYTEA;
ALTER TABLE sessions ADD COLUMN email_code_expires TIMESTAMPTZ;
ALTER TABLE sessions ADD COLUMN email_code_sent_at TIMESTAMPTZ;
ALTER TABLE sessions ADD COLUMN email_codes_sent INTEGER NOT NULL DEFAULT 0;

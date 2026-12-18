-- How the panel sends email for an account, such as alerts. The password is
-- sealed with KEEL_SECRET_KEY.
CREATE TABLE smtp_settings (
    user_id      BIGINT PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
    host         TEXT NOT NULL,
    port         INT NOT NULL CHECK (port BETWEEN 1 AND 65535),
    tls_mode     TEXT NOT NULL CHECK (tls_mode IN ('starttls', 'tls', 'none')),
    username     TEXT NOT NULL DEFAULT '',
    password     BYTEA,
    from_address TEXT NOT NULL,
    alert_email  TEXT NOT NULL DEFAULT '', -- empty: the account's own email
    updated_at   TIMESTAMPTZ NOT NULL DEFAULT now()
);

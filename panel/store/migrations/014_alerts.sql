-- Which alerts an account gets; they are sent through its SMTP settings.
ALTER TABLE smtp_settings
    ADD COLUMN alert_offline BOOLEAN NOT NULL DEFAULT true,
    ADD COLUMN alert_disk    BOOLEAN NOT NULL DEFAULT true,
    ADD COLUMN alert_load    BOOLEAN NOT NULL DEFAULT true,
    ADD COLUMN alert_cert    BOOLEAN NOT NULL DEFAULT true;

-- An alert whose email has been sent and whose recovery hasn't yet. A row
-- exists only while a problem is open, so a panel restart neither repeats
-- an alert nor loses a recovery. key tells apart alerts of one kind on a
-- server, such as the domain of a certificate.
CREATE TABLE alert_states (
    server_id   BIGINT NOT NULL REFERENCES servers(id) ON DELETE CASCADE,
    kind        TEXT NOT NULL CHECK (kind IN ('offline', 'disk', 'load', 'cert')),
    key         TEXT NOT NULL DEFAULT '',
    detail      TEXT NOT NULL DEFAULT '',
    notified_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (server_id, kind, key)
);

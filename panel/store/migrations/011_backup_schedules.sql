-- Scheduled backups: one schedule per site or database. "Off" is no row.
-- hour (and weekday for weekly ones) are in UTC.
CREATE TABLE backup_schedules (
    id             BIGSERIAL PRIMARY KEY,
    user_id        BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    site_id        BIGINT UNIQUE REFERENCES sites(id) ON DELETE CASCADE,
    database_id    BIGINT UNIQUE REFERENCES databases(id) ON DELETE CASCADE,
    frequency      TEXT NOT NULL CHECK (frequency IN ('daily', 'weekly')),
    weekday        INT NOT NULL DEFAULT 0 CHECK (weekday BETWEEN 0 AND 6), -- 0 is Sunday
    hour           INT NOT NULL CHECK (hour BETWEEN 0 AND 23),
    destination_id BIGINT REFERENCES storage_destinations(id) ON DELETE RESTRICT,
    keep           INT NOT NULL CHECK (keep BETWEEN 1 AND 365),
    last_run_at    TIMESTAMPTZ, -- the slot it last ran for
    last_result    TEXT NOT NULL DEFAULT '',
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    CHECK ((site_id IS NULL) <> (database_id IS NULL))
);

-- Retention only ever deletes scheduled backups, never ones made by hand.
ALTER TABLE backups ADD COLUMN scheduled BOOLEAN NOT NULL DEFAULT false;

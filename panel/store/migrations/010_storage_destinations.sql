-- S3-compatible buckets that can hold backups, per account. secret_key is
-- sealed with KEEL_SECRET_KEY and only reaches an agent when a job is sent.
CREATE TABLE storage_destinations (
    id          BIGSERIAL PRIMARY KEY,
    user_id     BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    name        TEXT NOT NULL,
    endpoint    TEXT NOT NULL,
    secure      BOOLEAN NOT NULL DEFAULT true,
    region      TEXT NOT NULL DEFAULT '',
    bucket      TEXT NOT NULL,
    prefix      TEXT NOT NULL DEFAULT '',
    path_style  BOOLEAN NOT NULL DEFAULT false,
    access_key  TEXT NOT NULL,
    secret_key  BYTEA NOT NULL,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT storage_destinations_user_name_key UNIQUE (user_id, name)
);

-- A backup in a bucket keeps its destination; a destination with backups
-- can't be removed.
ALTER TABLE backups DROP CONSTRAINT backups_storage_check;
ALTER TABLE backups ADD CONSTRAINT backups_storage_check CHECK (storage IN ('local', 's3'));
ALTER TABLE backups ADD COLUMN destination_id BIGINT REFERENCES storage_destinations(id) ON DELETE RESTRICT;
ALTER TABLE backups ADD CONSTRAINT backups_destination_check CHECK ((storage = 's3') = (destination_id IS NOT NULL));

-- Backups in a bucket outlive their server: removing a server keeps them,
-- with no server, so they can still be listed and deleted from their
-- storage. Its local backups are removed with it (DeleteServer).
ALTER TABLE backups ALTER COLUMN server_id DROP NOT NULL;
ALTER TABLE backups DROP CONSTRAINT backups_server_id_fkey;
ALTER TABLE backups ADD CONSTRAINT backups_server_id_fkey FOREIGN KEY (server_id) REFERENCES servers(id) ON DELETE SET NULL;
CREATE INDEX backups_destination_id_idx ON backups(destination_id, id DESC);

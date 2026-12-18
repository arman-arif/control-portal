-- The latest restore of each backup: its job, and when it last succeeded.
ALTER TABLE backups ADD COLUMN restore_job_id BIGINT REFERENCES jobs(id) ON DELETE SET NULL;
ALTER TABLE backups ADD COLUMN restored_at TIMESTAMPTZ;

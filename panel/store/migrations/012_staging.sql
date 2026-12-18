-- A staging copy points at the live site it was copied from. If the live
-- site is deleted, the copy becomes an ordinary site.
ALTER TABLE sites ADD COLUMN staging_of BIGINT REFERENCES sites(id) ON DELETE SET NULL;
-- The latest copy or push job of a staging site, to show how it went.
ALTER TABLE sites ADD COLUMN staging_job_id BIGINT REFERENCES jobs(id) ON DELETE SET NULL;

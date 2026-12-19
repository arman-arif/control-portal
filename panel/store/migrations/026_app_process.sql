-- Milestone 5, step 10: an app site's web process is a worker of kind 'app',
-- one per site. It listens on the site's port and is restarted by deploys.
ALTER TABLE workers ADD COLUMN kind TEXT NOT NULL DEFAULT 'worker' CHECK (kind IN ('worker', 'app'));
CREATE UNIQUE INDEX workers_site_app_key ON workers(site_id) WHERE kind = 'app';
ALTER TABLE workers ADD CONSTRAINT workers_app_one_process CHECK (kind <> 'app' OR processes = 1);

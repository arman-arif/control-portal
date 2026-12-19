-- Milestone 5, step 15: repositories on GitLab, Bitbucket and self-hosted
-- GitLab. For a host whose SSH keys the agent doesn't carry, the site keeps
-- the known_hosts lines its owner confirmed.
ALTER TABLE sites ADD COLUMN repo_host_keys TEXT NOT NULL DEFAULT '';

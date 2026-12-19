-- Per-server limits. A member with all_servers off sees and acts on only
-- the servers in member_servers. Admins always have all servers.
ALTER TABLE team_members ADD COLUMN all_servers BOOLEAN NOT NULL DEFAULT true;

CREATE TABLE member_servers (
    user_id   BIGINT NOT NULL REFERENCES team_members(user_id) ON DELETE CASCADE,
    server_id BIGINT NOT NULL REFERENCES servers(id) ON DELETE CASCADE,
    PRIMARY KEY (user_id, server_id)
);

-- The limit an invited person starts with; NULL is all servers.
ALTER TABLE team_invites ADD COLUMN server_ids BIGINT[];

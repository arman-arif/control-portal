-- Milestone 5, step 9: site types. A static site is only files; Node.js and
-- Python sites are apps that listen on a local port Nginx passes requests to.

ALTER TABLE sites ADD COLUMN type TEXT NOT NULL DEFAULT 'php'
    CHECK (type IN ('php', 'static', 'node', 'python'));
-- Where an app listens on 127.0.0.1; one port per app on a server.
ALTER TABLE sites ADD COLUMN port INT;
ALTER TABLE sites ADD CONSTRAINT sites_app_port_check
    CHECK ((type IN ('node', 'python')) = (port IS NOT NULL));
CREATE UNIQUE INDEX sites_server_port_key ON sites(server_id, port) WHERE port IS NOT NULL;

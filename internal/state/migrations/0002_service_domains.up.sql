-- Domains the edge proxy routes to a service. A domain belongs to at most one
-- service in the cluster.
CREATE TABLE service_domains (
    host       text PRIMARY KEY,
    service_id text NOT NULL REFERENCES services (id) ON DELETE CASCADE,
    -- Container port the service listens on for this domain.
    port       integer NOT NULL CHECK (port BETWEEN 1 AND 65535)
);

CREATE INDEX service_domains_service_id ON service_domains (service_id);

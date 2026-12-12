-- Replicas: copies of a stateless service on several servers. A service's
-- first replica stays services.node_id; the others are rows here. See
-- docs/adr/0034-replicas.md.
ALTER TABLE services ADD COLUMN replicas integer NOT NULL DEFAULT 1 CHECK (replicas BETWEEN 1 AND 20);

CREATE TABLE service_replicas (
    service_id text NOT NULL REFERENCES services (id) ON DELETE CASCADE,
    ordinal    integer NOT NULL CHECK (ordinal BETWEEN 2 AND 20),
    -- Null while the replica waits for a server.
    node_id    text REFERENCES nodes (id) ON DELETE SET NULL,
    PRIMARY KEY (service_id, ordinal)
);

CREATE INDEX service_replicas_node ON service_replicas (node_id);

-- Every replica of every service, the first included, with the workload it
-- runs as: <workload> for the first, <workload>-r<n> for the others.
CREATE VIEW placements AS
    SELECT s.id AS service_id, 1 AS ordinal, s.node_id, s.environment_id, s.name, s.workload
    FROM services s
    UNION ALL
    SELECT s.id, r.ordinal, r.node_id, s.environment_id, s.name, s.workload || '-r' || r.ordinal
    FROM service_replicas r JOIN services s ON s.id = r.service_id;

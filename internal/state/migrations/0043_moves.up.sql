-- Moves of a service, with the files in its volumes, from one server to
-- another. See docs/adr/0060-moving-a-service.md.
CREATE TABLE service_moves (
    service_id  text NOT NULL REFERENCES services (id) ON DELETE CASCADE,
    number      integer NOT NULL CHECK (number > 0),
    -- Random, so that a server never takes this move for one with the same
    -- number from before slipd was restored from a backup.
    id          text NOT NULL,
    -- Not foreign keys: a move outlives the servers it names.
    from_node   text NOT NULL,
    to_node     text NOT NULL,
    -- The Docker names, without Slipway's prefix, of the volumes that move.
    volumes     jsonb NOT NULL DEFAULT '[]',
    status      text NOT NULL CHECK (status IN ('preparing', 'copying', 'starting', 'returning', 'succeeded', 'failed')),
    message     text NOT NULL DEFAULT '',
    bytes       bigint NOT NULL DEFAULT 0,
    total_bytes bigint NOT NULL DEFAULT 0,
    files       bigint NOT NULL DEFAULT 0,
    created_at  timestamptz NOT NULL,
    -- When the service was told to stop, and when its files were all there.
    stopped_at  timestamptz,
    copied_at   timestamptz,
    finished_at timestamptz,
    -- The copy that is left over: on from_node after a move that succeeded,
    -- on to_node after one that failed. Empty: there is none.
    cleanup     text NOT NULL DEFAULT '' CHECK (cleanup IN ('', 'kept', 'deleting')),
    -- The files the service has now do not come from that copy, nor replace
    -- it: the copy may be the only one with what is in it.
    stray       boolean NOT NULL DEFAULT false,
    -- The service starts on the files to_node has already; none are copied.
    use_copy    boolean NOT NULL DEFAULT false,
    -- Why it could not be deleted.
    cleanup_error text NOT NULL DEFAULT '',
    -- from_node passes requests for the service's domains on to where it is
    -- now, until their DNS points there.
    forwarding  boolean NOT NULL DEFAULT false,
    PRIMARY KEY (service_id, number)
);
CREATE UNIQUE INDEX service_moves_active ON service_moves (service_id) WHERE status IN ('preparing', 'copying', 'starting', 'returning');

-- The servers that are part of an environment's private network: those that
-- run its services, and those that pass requests on to them.
CREATE VIEW environment_nodes AS
    SELECT environment_id, node_id FROM placements WHERE node_id IS NOT NULL
    UNION
    SELECT s.environment_id, m.from_node FROM service_moves m
    JOIN services s ON s.id = m.service_id JOIN nodes n ON n.id = m.from_node
    WHERE m.forwarding;

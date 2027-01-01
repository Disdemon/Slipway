-- A Postgres database with a second copy on another server (ADR-109). The row
-- stays when that is turned off, which its container still has to know.
CREATE TABLE failovers (
    service_id   text PRIMARY KEY REFERENCES services (id) ON DELETE CASCADE,
    -- preparing, switching, copying, on, leaving or off, and since when.
    stage        text NOT NULL,
    since        timestamptz NOT NULL,
    -- Why DokForge turned it off by itself.
    message      text NOT NULL DEFAULT '',
    -- The Debian release both copies run on, by its code name.
    codename     text NOT NULL,
    keeper_image text NOT NULL,
    -- How many copies were ever made, and how often keepers were.
    copies_made  int NOT NULL,
    keeper_gen   int NOT NULL,
    -- Patroni's count of changes of the main copy, and the last one.
    timeline     bigint NOT NULL DEFAULT 0,
    switched_at  timestamptz,
    -- Sealed with the project's key.
    passwords    jsonb NOT NULL
);

-- Where its copies and keepers are. node_id is null once that server was
-- removed from DokForge.
CREATE TABLE failover_parts (
    service_id text NOT NULL REFERENCES failovers (service_id) ON DELETE CASCADE,
    kind       text NOT NULL CHECK (kind IN ('copy', 'keeper')),
    n          int NOT NULL,
    node_id    text REFERENCES nodes (id) ON DELETE SET NULL,
    -- For a keeper: which making of keepers it is of, and whether it took the
    -- place of a lost one.
    gen        int NOT NULL DEFAULT 1,
    joins      boolean NOT NULL DEFAULT false,
    PRIMARY KEY (service_id, kind, n)
);

-- The servers that are part of an environment's private network: those that
-- run its services, those that pass requests on to them, and those that keep
-- a second copy or a vote.
CREATE OR REPLACE VIEW environment_nodes AS
    SELECT environment_id, node_id FROM placements WHERE node_id IS NOT NULL
    UNION
    SELECT s.environment_id, m.from_node FROM service_moves m
    JOIN services s ON s.id = m.service_id JOIN nodes n ON n.id = m.from_node
    WHERE m.forwarding
    UNION
    SELECT s.environment_id, p.node_id FROM failover_parts p
    JOIN services s ON s.id = p.service_id WHERE p.node_id IS NOT NULL;

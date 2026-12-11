-- The WireGuard mesh between nodes; see ADR-016.
ALTER TABLE nodes
    -- The node's block of the mesh: index n is the n-th block.
    ADD COLUMN mesh_index    integer UNIQUE CHECK (mesh_index >= 0),
    ADD COLUMN mesh_key      text NOT NULL DEFAULT '',
    ADD COLUMN mesh_endpoint text NOT NULL DEFAULT '';

-- The private network of an environment on a node: slot n is the n-th
-- subnet of the node's block. Slot 0 is the node's own.
CREATE TABLE mesh_networks (
    node_id        text NOT NULL REFERENCES nodes (id) ON DELETE CASCADE,
    environment_id text NOT NULL REFERENCES environments (id) ON DELETE CASCADE,
    slot           integer NOT NULL CHECK (slot > 0),
    PRIMARY KEY (node_id, environment_id),
    UNIQUE (node_id, slot)
);

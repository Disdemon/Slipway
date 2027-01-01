-- Apps that move over from the other platform on a server with one press. See
-- docs/adr/0137-moving-an-app-over.md.
CREATE TABLE old_moves (
    id             text PRIMARY KEY,
    node_id        text NOT NULL REFERENCES nodes (id) ON DELETE CASCADE,
    environment_id text NOT NULL REFERENCES environments (id) ON DELETE CASCADE,
    status         text NOT NULL,
    step           text NOT NULL DEFAULT '',
    services       text[] NOT NULL,
    -- The old apps it stops, by the service here each one became.
    apps           jsonb NOT NULL DEFAULT '[]',
    hosts          text[] NOT NULL DEFAULT '{}',
    jobs           text[] NOT NULL DEFAULT '{}',
    notes          text[] NOT NULL DEFAULT '{}',
    message        text NOT NULL DEFAULT '',
    started_at     timestamptz NOT NULL,
    stopped_at     timestamptz,
    finished_at    timestamptz
);

-- One at a time: an app that is being copied needs the server for itself.
CREATE UNIQUE INDEX old_moves_one ON old_moves (node_id) WHERE finished_at IS NULL;

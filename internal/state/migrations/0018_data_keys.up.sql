-- The data keys that seal stored secrets, each wrapped by the master key in
-- slipd's key file; see ADR-027. One is for cluster-wide settings, and one
-- for each project, deleted with it.
CREATE TABLE data_keys (
    scope      text PRIMARY KEY,
    project_id text UNIQUE REFERENCES projects (id) ON DELETE CASCADE,
    wrapped    bytea NOT NULL,
    -- master_id names the master key that wrapped it.
    master_id  text NOT NULL,
    created_at timestamptz NOT NULL,
    CHECK ((scope = 'settings') = (project_id IS NULL)),
    CHECK (project_id IS NULL OR scope = 'project:' || project_id)
);

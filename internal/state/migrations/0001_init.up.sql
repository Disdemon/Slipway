-- Servers that joined the cluster.
CREATE TABLE nodes (
    id            text PRIMARY KEY,
    hostname      text NOT NULL DEFAULT '',
    os            text NOT NULL DEFAULT '',
    arch          text NOT NULL DEFAULT '',
    agent_version text NOT NULL DEFAULT '',
    enrolled_at   timestamptz NOT NULL,
    -- Version of the node's desired state. Only ever increases.
    generation    bigint NOT NULL DEFAULT 1 CHECK (generation > 0)
);

-- Tokens for joining servers. Only a hash of the secret is kept.
CREATE TABLE join_tokens (
    id          text PRIMARY KEY,
    secret_hash text NOT NULL,
    created_at  timestamptz NOT NULL,
    expires_at  timestamptz NOT NULL,
    uses_left   integer NOT NULL CHECK (uses_left > 0)
);

CREATE TABLE projects (
    id         text PRIMARY KEY,
    name       text NOT NULL UNIQUE,
    created_at timestamptz NOT NULL
);

CREATE TABLE services (
    id             text PRIMARY KEY,
    project_id     text NOT NULL REFERENCES projects (id) ON DELETE RESTRICT,
    name           text NOT NULL,
    -- workload.Spec as JSON.
    spec           jsonb NOT NULL,
    -- Set when the operator pinned the service. Not a foreign key: a pinned
    -- service whose node is removed stays pinned, and unplaced.
    pinned_node_id text,
    -- Where the service is placed; NULL while unplaced.
    node_id        text REFERENCES nodes (id) ON DELETE SET NULL,
    -- True once the service has been placed. A service with volumes that has
    -- run somewhere is not moved automatically: its data is on that node.
    was_placed     boolean NOT NULL DEFAULT false,
    created_at     timestamptz NOT NULL,
    updated_at     timestamptz NOT NULL,
    UNIQUE (project_id, name)
);

CREATE INDEX services_node_id ON services (node_id);

INSERT INTO projects (id, name, created_at) VALUES ('prj_default', 'default', now());

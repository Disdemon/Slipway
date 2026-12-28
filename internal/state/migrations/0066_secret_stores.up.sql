-- An outside secret store that fills an environment's shared secrets
-- (ADR-108). credentials and secrets are sealed with the project's key.
CREATE TABLE secret_stores (
    environment_id text PRIMARY KEY REFERENCES environments (id) ON DELETE CASCADE,
    config         jsonb NOT NULL,
    credentials    jsonb NOT NULL,
    -- What it had when it was last read, by name.
    secrets        jsonb NOT NULL,
    -- What was not taken over, and what was kept though it is gone there.
    left_out       jsonb NOT NULL DEFAULT '[]',
    changed_at     timestamptz NOT NULL,
    synced_at      timestamptz NOT NULL,
    -- Failures in a row since, the newest try and what went wrong.
    failures       int NOT NULL DEFAULT 0,
    tried_at       timestamptz NOT NULL,
    error          text NOT NULL DEFAULT ''
);

-- The name and logo a team puts on its dashboard, and the look members start
-- with (ADR-096).
CREATE TABLE brand (
    singleton  boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    -- Empty is DokForge's own.
    name       text NOT NULL DEFAULT '',
    look       text NOT NULL DEFAULT '',
    accent     text NOT NULL DEFAULT '',
    logo       bytea,
    logo_type  text NOT NULL DEFAULT '',
    updated_at timestamptz NOT NULL
);

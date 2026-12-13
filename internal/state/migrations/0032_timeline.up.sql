-- The project timeline (ADR-043): what each deploy changed and who made it,
-- and the changes to a service that deploy nothing.
ALTER TABLE deploys
    ADD COLUMN changes       jsonb NOT NULL DEFAULT '[]',
    ADD COLUMN actor         text NOT NULL DEFAULT '',
    ADD COLUMN actor_address text NOT NULL DEFAULT '';

CREATE TABLE config_changes (
    id             bigserial PRIMARY KEY,
    service_id     text NOT NULL REFERENCES services (id) ON DELETE CASCADE,
    -- What changed, by name: never a variable's or a secret's value.
    changes        jsonb NOT NULL,
    actor          text NOT NULL DEFAULT '',
    actor_address  text NOT NULL DEFAULT '',
    created_at     timestamptz NOT NULL
);
CREATE INDEX config_changes_service ON config_changes (service_id, created_at);
CREATE INDEX deploys_created ON deploys (created_at);
CREATE INDEX alerts_project ON alerts (project, started_at);
CREATE INDEX audit_log_project_at ON audit_log (project, at);

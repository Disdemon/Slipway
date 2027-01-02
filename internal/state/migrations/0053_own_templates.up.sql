-- Templates people saved from their projects. files holds template.toml and
-- dokforge.toml, which have no secrets; choices is what they chose for each
-- variable, for the next time they save it.
-- See docs/adr/0084-own-templates.md.
CREATE TABLE own_templates (
    name        text PRIMARY KEY,
    files       jsonb NOT NULL,
    choices     jsonb NOT NULL,
    project     text NOT NULL,
    environment text NOT NULL,
    saved_by    text NOT NULL,
    created_at  timestamptz NOT NULL,
    updated_at  timestamptz NOT NULL
);

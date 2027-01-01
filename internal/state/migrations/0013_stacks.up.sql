-- Compose files deployed into an environment, and the services each one
-- made. See docs/adr/0019-compose.md.
CREATE TABLE stacks (
    id             text PRIMARY KEY,
    environment_id text NOT NULL REFERENCES environments (id) ON DELETE CASCADE,
    name           text NOT NULL,
    -- Where the file comes from, for one in a repository; null when pasted.
    git            jsonb,
    -- The file as last applied, and the commit it came from.
    content        text NOT NULL,
    commit         text NOT NULL DEFAULT '',
    -- The DokForge services the file makes, and what it left out.
    services       jsonb NOT NULL DEFAULT '[]',
    warnings       jsonb NOT NULL DEFAULT '[]',
    error          text NOT NULL DEFAULT '',
    created_at     timestamptz NOT NULL,
    applied_at     timestamptz NOT NULL,
    UNIQUE (environment_id, name)
);
CREATE INDEX stacks_git ON stacks (lower(git->>'repository'), (git->>'branch')) WHERE git IS NOT NULL;

ALTER TABLE services ADD COLUMN stack_id text REFERENCES stacks (id) ON DELETE SET NULL;

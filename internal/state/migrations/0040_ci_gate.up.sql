-- Deploy only when CI passes (ADR-052): a pushed commit's build is held
-- until the git host reports every check of the commit succeeded.
ALTER TABLE builds DROP CONSTRAINT builds_status_check;
ALTER TABLE builds ADD CONSTRAINT builds_status_check
    CHECK (status IN ('waiting', 'queued', 'running', 'succeeded', 'failed', 'canceled', 'ci_failed'));

-- held is true for a build that was never given to a builder: it waits for
-- CI, or ended doing so.
ALTER TABLE builds ADD COLUMN held boolean NOT NULL DEFAULT false;
-- A link to the check that holds or failed the build.
ALTER TABLE builds ADD COLUMN ci_url text NOT NULL DEFAULT '';
-- When to ask the host again.
ALTER TABLE builds ADD COLUMN ci_next_at timestamptz;
-- Since when every check was seen to have succeeded, and how many there were.
ALTER TABLE builds ADD COLUMN ci_green_at timestamptz;
ALTER TABLE builds ADD COLUMN ci_checks integer NOT NULL DEFAULT 0;

CREATE INDEX builds_waiting ON builds (ci_next_at) WHERE status = 'waiting';

DROP INDEX builds_waiting;
UPDATE builds SET status = 'canceled', finished_at = coalesce(finished_at, created_at) WHERE status IN ('waiting', 'ci_failed');
ALTER TABLE builds DROP COLUMN ci_checks;
ALTER TABLE builds DROP COLUMN ci_green_at;
ALTER TABLE builds DROP COLUMN ci_next_at;
ALTER TABLE builds DROP COLUMN ci_url;
ALTER TABLE builds DROP COLUMN held;
ALTER TABLE builds DROP CONSTRAINT builds_status_check;
ALTER TABLE builds ADD CONSTRAINT builds_status_check
    CHECK (status IN ('queued', 'running', 'succeeded', 'failed', 'canceled'));

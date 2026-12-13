DROP INDEX IF EXISTS audit_log_project_at;
DROP INDEX IF EXISTS alerts_project;
DROP INDEX IF EXISTS deploys_created;
DROP TABLE IF EXISTS config_changes;
ALTER TABLE deploys DROP COLUMN IF EXISTS changes, DROP COLUMN IF EXISTS actor, DROP COLUMN IF EXISTS actor_address;

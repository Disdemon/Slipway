-- The databases a backup holds, as the agent that made it says. Empty for one
-- that has only the app's, and for engines with one.
ALTER TABLE backups ADD COLUMN databases text[] NOT NULL DEFAULT '{}';
-- When the node began: a server does one at a time, and the wait is not held
-- against a backup.
ALTER TABLE backups ADD COLUMN started_at timestamptz;

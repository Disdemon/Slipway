ALTER TABLE nodes DROP COLUMN restic;
ALTER TABLE backups DROP COLUMN forget;
ALTER TABLE backups DROP COLUMN added;
ALTER TABLE backups DROP COLUMN snapshot;
ALTER TABLE backups DROP COLUMN format;
DROP TABLE backup_repositories;

UPDATE backups SET trigger = 'manual' WHERE trigger = 'before-restore';
ALTER TABLE backups DROP CONSTRAINT backups_trigger_check;
ALTER TABLE backups ADD CONSTRAINT backups_trigger_check CHECK (trigger IN ('manual', 'schedule'));
ALTER TABLE backups DROP COLUMN after_number;
ALTER TABLE services DROP COLUMN volume_backup;

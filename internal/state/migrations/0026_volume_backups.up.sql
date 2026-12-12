-- Volume backups: a copy of the files in a service's volumes, in the same
-- table and bucket as database backups, with engine 'volumes'. See
-- docs/adr/0037-volume-backups.md.

-- A service's schedule, how many scheduled backups it keeps, and whether
-- it is stopped while its volumes are copied.
ALTER TABLE services ADD COLUMN volume_backup jsonb;

-- A restore of volumes first backs up what is there ('before-restore'),
-- and waits for that backup: after_number.
ALTER TABLE backups ADD COLUMN after_number integer;
ALTER TABLE backups DROP CONSTRAINT backups_trigger_check;
ALTER TABLE backups ADD CONSTRAINT backups_trigger_check CHECK (trigger IN ('manual', 'schedule', 'before-restore'));

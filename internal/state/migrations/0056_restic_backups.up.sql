-- Volume backups with restic: one repository per service in the backup
-- storage. See docs/adr/0090-restic-volume-backups.md.

-- The repository's password, sealed with the settings key. No foreign key:
-- the objects stay in the bucket when the service goes, as archives do, and
-- only the password opens them.
CREATE TABLE backup_repositories (
    service_id  text PRIMARY KEY,
    project     text NOT NULL,
    environment text NOT NULL,
    service     text NOT NULL,
    password    text NOT NULL,
    -- Where it is under the storage's prefix. The name is new with each
    -- password, so slipd never meets a repository it cannot open.
    object_key  text NOT NULL,
    -- The last time restic check found it sound.
    checked_at  timestamptz,
    created_at  timestamptz NOT NULL
);

-- A backup is a whole archive (format '') or a snapshot in the repository.
ALTER TABLE backups ADD COLUMN format text NOT NULL DEFAULT '' CHECK (format IN ('', 'restic'));
ALTER TABLE backups ADD COLUMN snapshot text NOT NULL DEFAULT '';
-- Bytes the backup added to the repository.
ALTER TABLE backups ADD COLUMN added bigint NOT NULL DEFAULT 0;
-- The snapshots a scheduled backup forgets once it has succeeded.
ALTER TABLE backups ADD COLUMN forget text[] NOT NULL DEFAULT '{}';

-- The node's agent, as it last connected, backs volumes up with restic.
ALTER TABLE nodes ADD COLUMN restic boolean NOT NULL DEFAULT false;

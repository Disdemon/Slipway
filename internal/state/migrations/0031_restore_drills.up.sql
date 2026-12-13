-- Restore drills and Postgres point-in-time recovery. See
-- docs/adr/0042-restore-drills-and-pitr.md.

-- A drill restores a backup (restore_of) into a throwaway database and
-- checks it. A base backup is a Postgres database's files, the start of
-- point-in-time recovery; a pitr job fills a new database from one of
-- another database's base backups (source_service_id, restore_of) and its
-- write-ahead log, up to target_time.
ALTER TABLE backups DROP CONSTRAINT backups_kind_check;
ALTER TABLE backups ADD CONSTRAINT backups_kind_check CHECK (kind IN ('backup', 'restore', 'drill', 'base', 'pitr'));
-- What a backup counted right after it was made, and what a drill's copy
-- held: tables or collections, and their rows, documents or keys.
ALTER TABLE backups ADD COLUMN objects bigint;
ALTER TABLE backups ADD COLUMN rows bigint;
-- The first write-ahead log segment a base backup needs.
ALTER TABLE backups ADD COLUMN wal_start text NOT NULL DEFAULT '';
ALTER TABLE backups ADD COLUMN target_time timestamptz;
ALTER TABLE backups ADD COLUMN source_service_id text REFERENCES services (id) ON DELETE SET NULL;

-- How a database's drills run, and its point-in-time recovery, if on.
ALTER TABLE services ADD COLUMN drill jsonb;
ALTER TABLE services ADD COLUMN pitr jsonb;
-- Set on a database made by a point-in-time restore: where from, to when,
-- and whether its data is in place yet.
ALTER TABLE services ADD COLUMN restored_from jsonb;

-- The write-ahead log segments shipped to the bucket, per database.
CREATE TABLE wal_segments (
    service_id  text NOT NULL REFERENCES services (id) ON DELETE CASCADE,
    name        text NOT NULL,
    -- The object in the bucket, under its prefix.
    object_key  text NOT NULL,
    size        bigint NOT NULL,
    -- When Postgres put it in the spool: nothing in it is newer.
    archived_at timestamptz NOT NULL,
    created_at  timestamptz NOT NULL,
    PRIMARY KEY (service_id, name)
);
CREATE INDEX wal_segments_archived ON wal_segments (service_id, archived_at);

-- How shipping is going, from the node's last report.
CREATE TABLE pitr_status (
    service_id     text PRIMARY KEY REFERENCES services (id) ON DELETE CASCADE,
    pending        integer NOT NULL DEFAULT 0,
    oldest_pending timestamptz,
    error          text NOT NULL DEFAULT '',
    -- When the node last found the spool empty: everything Postgres had
    -- archived by then is in the bucket.
    caught_up_at   timestamptz,
    reported_at    timestamptz NOT NULL
);

-- A service can be a database DokForge runs; see ADR-012.
ALTER TABLE services ADD COLUMN database jsonb;

-- Where database backups go: one S3-compatible bucket.
CREATE TABLE backup_storage (
    singleton  boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    endpoint   text NOT NULL,
    region     text NOT NULL,
    bucket     text NOT NULL,
    prefix     text NOT NULL DEFAULT '',
    path_style boolean NOT NULL DEFAULT false,
    access_key text NOT NULL,
    secret_key text NOT NULL,
    updated_at timestamptz NOT NULL
);

-- Backups and restores of a database, numbered per service.
CREATE TABLE backups (
    service_id  text NOT NULL REFERENCES services (id) ON DELETE CASCADE,
    number      integer NOT NULL CHECK (number > 0),
    kind        text NOT NULL CHECK (kind IN ('backup', 'restore')),
    trigger     text NOT NULL CHECK (trigger IN ('manual', 'schedule')),
    status      text NOT NULL CHECK (status IN ('queued', 'running', 'succeeded', 'failed')),
    engine      text NOT NULL,
    -- The object in the bucket, under its prefix: written by a backup, read
    -- by a restore.
    object_key  text NOT NULL,
    -- The backup a restore restores.
    restore_of  integer,
    size        bigint NOT NULL DEFAULT 0,
    message     text NOT NULL DEFAULT '',
    created_at  timestamptz NOT NULL,
    finished_at timestamptz,
    PRIMARY KEY (service_id, number)
);
CREATE INDEX backups_active ON backups (status) WHERE status IN ('queued', 'running');

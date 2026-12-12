-- Backups of the control plane itself, encrypted to a recovery key whose
-- public half is kept here. See docs/adr/0030-control-plane-backup.md.
CREATE TABLE control_plane_backup (
    singleton        boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    -- The recovery key's X25519 public half; its private half is never stored.
    recovery_public  bytea NOT NULL CHECK (length(recovery_public) = 32),
    key_id           text NOT NULL,
    key_set_at       timestamptz NOT NULL,
    key_set_by       text NOT NULL DEFAULT '',
    -- The last backup tried, and the last one that worked.
    last_trigger     text NOT NULL DEFAULT '',
    last_started_at  timestamptz,
    last_finished_at timestamptz,
    last_ok          boolean NOT NULL DEFAULT false,
    last_name        text NOT NULL DEFAULT '',
    last_size        bigint NOT NULL DEFAULT 0,
    last_error       text NOT NULL DEFAULT '',
    last_success_at  timestamptz
);

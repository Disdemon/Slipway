-- Moving a database to a newer version, and practising that. See
-- docs/adr/0119-database-care.md.
CREATE TABLE database_upgrades (
    service_id    text NOT NULL REFERENCES services (id) ON DELETE CASCADE,
    number        integer NOT NULL CHECK (number > 0),
    -- Random, as for service_moves.
    id            text NOT NULL,
    -- A practice copies the data and throws the copy away.
    practice      boolean NOT NULL,
    from_version  text NOT NULL,
    to_version    text NOT NULL,
    node_id       text NOT NULL,
    -- The service that runs the new version until the database takes over its
    -- data. Not a foreign key: it goes before the upgrade is over.
    helper_id     text NOT NULL,
    helper        text NOT NULL,
    -- The volumes, by their names in the environment.
    old_volume    text NOT NULL,
    new_volume    text NOT NULL,
    status        text NOT NULL CHECK (status IN ('starting', 'copying', 'switching', 'undoing', 'returning',
                                                  'succeeded', 'failed', 'returned')),
    message       text NOT NULL DEFAULT '',
    objects       bigint NOT NULL DEFAULT 0,
    rows          bigint NOT NULL DEFAULT 0,
    created_at    timestamptz NOT NULL,
    -- When the copying began, which unless it is a practice is when the
    -- database stopped taking writes, and when all the data was there.
    copying_at    timestamptz,
    copied_at     timestamptz,
    finished_at   timestamptz,
    -- The point-in-time recovery to turn on again once it is over.
    pitr          jsonb,
    -- The volume that is left over: the old data after an upgrade, the newer
    -- one after going back or a failure. Empty: there is none.
    cleanup       text NOT NULL DEFAULT '' CHECK (cleanup IN ('', 'kept', 'deleting')),
    cleanup_error text NOT NULL DEFAULT '',
    PRIMARY KEY (service_id, number)
);
CREATE UNIQUE INDEX database_upgrades_active ON database_upgrades (service_id)
    WHERE status IN ('starting', 'copying', 'switching', 'undoing', 'returning');

-- When DokForge last changed a database's passwords, and that the data of one
-- restored to a time before still has the old ones.
ALTER TABLE services ADD COLUMN password_changed_at timestamptz;
ALTER TABLE services ADD COLUMN password_due boolean NOT NULL DEFAULT false;

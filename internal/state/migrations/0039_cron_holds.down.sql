-- Roll back when no run is held. A run that is becomes, to the older slipd, a
-- queued run its server has not started since it was due: it is marked missed
-- at once if that is ten minutes ago.
ALTER TABLE cron_runs
    DROP COLUMN held_at,
    DROP COLUMN released_at,
    DROP COLUMN held_deploy,
    DROP COLUMN hold_expired,
    DROP COLUMN hold_note;

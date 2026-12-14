ALTER TABLE cron_runs
    DROP COLUMN held_at,
    DROP COLUMN released_at,
    DROP COLUMN held_deploy,
    DROP COLUMN hold_expired,
    DROP COLUMN hold_note;

-- Cron runs held while their service's pre-deploy command runs. See
-- docs/adr/0048-pre-deploy-command.md.
ALTER TABLE cron_runs
    -- When the run was first held, and when it was let go.
    ADD COLUMN held_at      timestamptz,
    ADD COLUMN released_at  timestamptz,
    -- The deploy whose command it waited for.
    ADD COLUMN held_deploy  integer,
    -- It waited as long as it may: it starts on the version still serving.
    ADD COLUMN hold_expired boolean NOT NULL DEFAULT false,
    -- What it waited for and how that ended, for people.
    ADD COLUMN hold_note    text NOT NULL DEFAULT '';

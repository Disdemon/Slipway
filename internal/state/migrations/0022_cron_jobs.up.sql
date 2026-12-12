-- Cron jobs: commands a service runs on a schedule, each run in a fresh
-- container from its image. See docs/adr/0033-cron-jobs.md.
CREATE TABLE cron_jobs (
    id              text PRIMARY KEY,
    service_id      text NOT NULL REFERENCES services (id) ON DELETE CASCADE,
    name            text NOT NULL,
    schedule        text NOT NULL,
    timezone        text NOT NULL DEFAULT 'UTC',
    command         text NOT NULL,
    -- What a run that is due does while the last one is still going.
    overlap         text NOT NULL DEFAULT 'skip' CHECK (overlap IN ('skip', 'queue', 'replace')),
    timeout_seconds integer NOT NULL CHECK (timeout_seconds > 0),
    retries         integer NOT NULL DEFAULT 0 CHECK (retries BETWEEN 0 AND 5),
    enabled         boolean NOT NULL DEFAULT true,
    -- When the schedule next fires; null while the job is off.
    next_at         timestamptz,
    created_at      timestamptz NOT NULL,
    updated_at      timestamptz NOT NULL,
    UNIQUE (service_id, name)
);
CREATE INDEX cron_jobs_due ON cron_jobs (next_at) WHERE enabled;

CREATE TABLE cron_runs (
    job_id          text NOT NULL REFERENCES cron_jobs (id) ON DELETE CASCADE,
    number          integer NOT NULL CHECK (number > 0),
    trigger         text NOT NULL CHECK (trigger IN ('schedule', 'manual', 'retry')),
    -- 1 for a first try, 2 and up for retries.
    attempt         integer NOT NULL DEFAULT 1,
    status          text NOT NULL CHECK (status IN
                        ('queued', 'running', 'succeeded', 'failed', 'timed_out', 'skipped', 'missed', 'cancelled')),
    -- The command and timeout as they were when the run was made.
    command         text NOT NULL,
    timeout_seconds integer NOT NULL,
    -- The server that ran it.
    node_id         text,
    scheduled_for   timestamptz,
    -- A retry waits until then.
    not_before      timestamptz NOT NULL,
    started_at      timestamptz,
    finished_at     timestamptz,
    exit_code       integer,
    message         text NOT NULL DEFAULT '',
    -- The end of what the run printed.
    output          text NOT NULL DEFAULT '',
    created_at      timestamptz NOT NULL,
    PRIMARY KEY (job_id, number)
);
CREATE INDEX cron_runs_active ON cron_runs (job_id, number) WHERE status IN ('queued', 'running');
CREATE INDEX cron_runs_created ON cron_runs (created_at);

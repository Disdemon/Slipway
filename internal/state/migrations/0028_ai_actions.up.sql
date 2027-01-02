-- AI actions: plans the AI proposes after a diagnosis, and the policies
-- that say which of its actions run without a person's approval. See
-- docs/adr/0039-ai-actions.md.

-- The alert a diagnosis was started for, if an alert started it.
ALTER TABLE diagnoses ADD COLUMN alert_id bigint;

CREATE TABLE ai_plans (
    id               bigserial PRIMARY KEY,
    environment_id   text NOT NULL REFERENCES environments (id) ON DELETE CASCADE,
    -- The service whose diagnosis proposed it, and that diagnosis.
    service          text NOT NULL,
    diagnosis_number integer NOT NULL,
    alert_id         bigint,
    summary          text NOT NULL DEFAULT '',
    -- The tool calls, with what the policies decided for each and, once
    -- run, how each went and how to undo it.
    steps            jsonb NOT NULL DEFAULT '[]',
    status           text NOT NULL CHECK (status IN ('no_action', 'proposed', 'blocked', 'running', 'succeeded',
                                                     'failed', 'denied', 'expired', 'undoing', 'undone')),
    requested_by     text NOT NULL DEFAULT '',
    -- Who approved or denied it, or the policy that approved it.
    decided_by       text NOT NULL DEFAULT '',
    decided_at       timestamptz,
    auto             boolean NOT NULL DEFAULT false,
    undone_by        text NOT NULL DEFAULT '',
    -- What DokForge found after it ran: the deploys it made, and how they
    -- ended.
    verification     text NOT NULL DEFAULT '',
    message          text NOT NULL DEFAULT '',
    created_at       timestamptz NOT NULL,
    finished_at      timestamptz
);
CREATE INDEX ai_plans_status ON ai_plans (status, created_at);
CREATE INDEX ai_plans_environment ON ai_plans (environment_id, created_at);

CREATE TABLE ai_policies (
    id          bigserial PRIMARY KEY,
    -- Empty matches any project or environment.
    project     text NOT NULL DEFAULT '',
    environment text NOT NULL DEFAULT '',
    -- Empty matches every tool.
    tools       text[] NOT NULL DEFAULT '{}',
    mode        text NOT NULL CHECK (mode IN ('auto', 'approve', 'off')),
    -- When it applies: days of the week (0 is Sunday; empty is every day)
    -- and a time of day from start_time to end_time ('' is all day), in
    -- time_zone.
    days        integer[] NOT NULL DEFAULT '{}',
    start_time  text NOT NULL DEFAULT '',
    end_time    text NOT NULL DEFAULT '',
    time_zone   text NOT NULL DEFAULT 'UTC',
    created_by  text NOT NULL DEFAULT '',
    created_at  timestamptz NOT NULL
);

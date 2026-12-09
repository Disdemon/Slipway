-- Every change to a service's workload spec, numbered per service. See
-- docs/adr/0006-health-gated-deploys-and-rollback.md.
CREATE TABLE deploys (
    service_id  text NOT NULL REFERENCES services (id) ON DELETE CASCADE,
    number      integer NOT NULL CHECK (number > 0),
    -- workload.Spec as JSON, as the service had it.
    spec        jsonb NOT NULL,
    status      text NOT NULL CHECK (status IN ('pending', 'succeeded', 'failed', 'superseded')),
    message     text NOT NULL DEFAULT '',
    -- On a rollback, the deploy whose spec it restores.
    rollback_of integer,
    -- True for a rollback slipd made because a deploy failed.
    automatic   boolean NOT NULL DEFAULT false,
    created_at  timestamptz NOT NULL,
    finished_at timestamptz,
    PRIMARY KEY (service_id, number)
);

CREATE INDEX deploys_pending ON deploys (service_id) WHERE status = 'pending';

-- Existing services start with deploy 1. The next status report settles it.
INSERT INTO deploys (service_id, number, spec, status, created_at)
SELECT id, 1, spec, 'pending', updated_at FROM services;

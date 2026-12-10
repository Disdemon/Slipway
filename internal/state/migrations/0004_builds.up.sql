-- Builds from git. See docs/adr/0007-builds-from-git.md.

-- A builder runs BuildKit. Its limits cap all builds; 0 means half the
-- server's cores or memory.
ALTER TABLE nodes
    ADD COLUMN builder            boolean NOT NULL DEFAULT false,
    ADD COLUMN build_cpu_millis   bigint  NOT NULL DEFAULT 0 CHECK (build_cpu_millis >= 0),
    ADD COLUMN build_memory_bytes bigint  NOT NULL DEFAULT 0 CHECK (build_memory_bytes >= 0);

ALTER TABLE services
    -- state.GitSource as JSON, for a service built from git.
    ADD COLUMN git            jsonb,
    -- Token for the repository: private repositories and commit statuses.
    -- Never returned by the API.
    ADD COLUMN git_token      text,
    -- The push webhook: its URL path segment and HMAC secret.
    ADD COLUMN webhook_id     text UNIQUE,
    ADD COLUMN webhook_secret text;

CREATE TABLE builds (
    service_id  text NOT NULL REFERENCES services (id) ON DELETE CASCADE,
    number      integer NOT NULL CHECK (number > 0),
    -- The git source as it was when the build was queued.
    source      jsonb NOT NULL,
    -- Full commit SHA, and the branch it was the head of.
    commit      text NOT NULL,
    branch      text NOT NULL,
    -- change: the service was created or its source changed; push: a
    -- webhook; manual: slip deploy.
    trigger     text NOT NULL CHECK (trigger IN ('change', 'push', 'manual')),
    -- First line of the commit message, when known.
    title       text NOT NULL DEFAULT '',
    -- Tag the image gets.
    image       text NOT NULL,
    status      text NOT NULL CHECK (status IN ('queued', 'running', 'succeeded', 'failed', 'canceled')),
    message     text NOT NULL DEFAULT '',
    -- The end of the log, and the size of the whole log.
    log         text NOT NULL DEFAULT '',
    log_size    bigint NOT NULL DEFAULT 0,
    -- The deploy a successful build made.
    deploy      integer,
    created_at  timestamptz NOT NULL,
    started_at  timestamptz,
    finished_at timestamptz,
    PRIMARY KEY (service_id, number)
);

CREATE INDEX builds_active ON builds (service_id) WHERE status IN ('queued', 'running');

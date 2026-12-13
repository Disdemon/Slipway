-- Uptime checks, probes, status pages and incidents (ADR-041).

-- A check of a public address. Auto checks are made for every service
-- domain (outside previews) and removed with it; people add the others.
CREATE TABLE uptime_checks (
    id               bigserial PRIMARY KEY,
    project_id       text NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    -- Set for an auto check: the service whose domain it checks.
    service_id       text REFERENCES services (id) ON DELETE CASCADE,
    domain           text NOT NULL DEFAULT '',
    auto             boolean NOT NULL DEFAULT false,
    name             text NOT NULL,
    kind             text NOT NULL CHECK (kind IN ('http', 'keyword', 'tcp')),
    target           text NOT NULL,
    expected_status  integer NOT NULL DEFAULT 0,
    keyword          text NOT NULL DEFAULT '',
    interval_seconds integer NOT NULL DEFAULT 60 CHECK (interval_seconds BETWEEN 30 AND 3600),
    timeout_seconds  integer NOT NULL DEFAULT 10 CHECK (timeout_seconds BETWEEN 1 AND 60),
    enabled          boolean NOT NULL DEFAULT true,
    -- What the places that ran it agree on: up, down or unknown.
    status           text NOT NULL DEFAULT 'unknown',
    status_since     timestamptz,
    last_checked_at  timestamptz,
    last_latency_ms  integer NOT NULL DEFAULT 0,
    last_error       text NOT NULL DEFAULT '',
    cert_expires_at  timestamptz,
    created_at       timestamptz NOT NULL
);
CREATE UNIQUE INDEX uptime_checks_auto_domain ON uptime_checks (domain) WHERE auto;
CREATE INDEX uptime_checks_project ON uptime_checks (project_id);

-- Each run of a check, from each place; kept 7 days.
CREATE TABLE uptime_results (
    check_id    bigint NOT NULL REFERENCES uptime_checks (id) ON DELETE CASCADE,
    -- node:<id> or probe:<id>.
    location    text NOT NULL,
    at          timestamptz NOT NULL,
    ok          boolean NOT NULL,
    status_code integer NOT NULL DEFAULT 0,
    latency_ms  integer NOT NULL DEFAULT 0,
    error       text NOT NULL DEFAULT ''
);
CREATE INDEX uptime_results_check_at ON uptime_results (check_id, at);
CREATE INDEX uptime_results_at ON uptime_results (at);

-- A day of a check: how long it was up and down, and its response times;
-- kept 90 days.
CREATE TABLE uptime_days (
    check_id     bigint NOT NULL REFERENCES uptime_checks (id) ON DELETE CASCADE,
    day          date NOT NULL,
    up_seconds   integer NOT NULL DEFAULT 0,
    down_seconds integer NOT NULL DEFAULT 0,
    latency_sum  bigint NOT NULL DEFAULT 0,
    latency_n    integer NOT NULL DEFAULT 0,
    PRIMARY KEY (check_id, day)
);

-- A machine outside the cluster that runs checks, with its token's hash.
CREATE TABLE uptime_probes (
    id           text PRIMARY KEY,
    name         text NOT NULL UNIQUE,
    token_hash   bytea NOT NULL UNIQUE,
    prefix       text NOT NULL,
    created_at   timestamptz NOT NULL,
    last_seen_at timestamptz,
    last_address text NOT NULL DEFAULT ''
);

CREATE TABLE status_pages (
    id          bigserial PRIMARY KEY,
    slug        text NOT NULL UNIQUE,
    title       text NOT NULL,
    domain      text UNIQUE,
    description text NOT NULL DEFAULT '',
    logo_url    text NOT NULL DEFAULT '',
    accent      text NOT NULL DEFAULT '',
    -- Groups of components: [{name, components: [{check_id, name}]}].
    groups      jsonb NOT NULL DEFAULT '[]',
    created_at  timestamptz NOT NULL,
    updated_at  timestamptz NOT NULL
);

-- An incident: opened by a check going down (and closed when it recovers),
-- or written by a person on a status page.
CREATE TABLE incidents (
    id          bigserial PRIMARY KEY,
    check_id    bigint REFERENCES uptime_checks (id) ON DELETE CASCADE,
    page_id     bigint REFERENCES status_pages (id) ON DELETE CASCADE,
    title       text NOT NULL,
    status      text NOT NULL CHECK (status IN ('investigating', 'identified', 'monitoring', 'resolved')),
    impact      text NOT NULL DEFAULT 'major' CHECK (impact IN ('minor', 'major', 'maintenance')),
    auto        boolean NOT NULL DEFAULT false,
    started_at  timestamptz NOT NULL,
    resolved_at timestamptz
);
CREATE INDEX incidents_started ON incidents (started_at);
CREATE UNIQUE INDEX incidents_open_auto ON incidents (check_id) WHERE auto AND resolved_at IS NULL;

CREATE TABLE incident_updates (
    id          bigserial PRIMARY KEY,
    incident_id bigint NOT NULL REFERENCES incidents (id) ON DELETE CASCADE,
    status      text NOT NULL,
    message     text NOT NULL,
    by_name     text NOT NULL DEFAULT '',
    created_at  timestamptz NOT NULL
);
CREATE INDEX incident_updates_incident ON incident_updates (incident_id);

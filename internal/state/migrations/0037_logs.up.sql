-- Stored logs and log drains (ADR-048).

-- How every server stores its workloads' logs. Without a row, the defaults:
-- 7 days, 1024 MB, HTTP request logs on.
CREATE TABLE log_settings (
    singleton      boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    retention_days integer NOT NULL CHECK (retention_days BETWEEN 1 AND 90),
    max_mb         integer NOT NULL CHECK (max_mb BETWEEN 100 AND 102400),
    http_logs      boolean NOT NULL,
    updated_at     timestamptz NOT NULL
);

-- HTTP endpoints new log lines are posted to. url and headers (a JSON
-- object) are sealed with the settings key: either may hold a token.
CREATE TABLE log_drains (
    id         text PRIMARY KEY,
    name       text NOT NULL,
    url        text NOT NULL,
    headers    text NOT NULL,
    format     text NOT NULL CHECK (format IN ('ndjson', 'json')),
    app        boolean NOT NULL,
    http       boolean NOT NULL,
    projects   text[] NOT NULL DEFAULT '{}',
    created_at timestamptz NOT NULL
);

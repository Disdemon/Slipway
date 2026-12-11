-- Resource use, one row a minute, kept 7 days; see ADR-014.
CREATE TABLE node_metrics (
    node_id      text NOT NULL REFERENCES nodes (id) ON DELETE CASCADE,
    at           timestamptz NOT NULL,
    cpu          double precision NOT NULL,
    cpus         integer NOT NULL DEFAULT 0,
    memory_used  bigint NOT NULL,
    memory_total bigint NOT NULL,
    disk_used    bigint NOT NULL,
    disk_total   bigint NOT NULL,
    net_rx       bigint NOT NULL,
    net_tx       bigint NOT NULL,
    PRIMARY KEY (node_id, at)
);

-- By workload name (the service's container name), which outlives a move
-- to another node.
CREATE TABLE workload_metrics (
    workload     text NOT NULL,
    at           timestamptz NOT NULL,
    node_id      text NOT NULL REFERENCES nodes (id) ON DELETE CASCADE,
    cpu          double precision NOT NULL,
    memory_used  bigint NOT NULL,
    memory_limit bigint NOT NULL,
    net_rx       bigint NOT NULL,
    net_tx       bigint NOT NULL,
    restarts     integer NOT NULL,
    PRIMARY KEY (workload, at)
);
CREATE INDEX workload_metrics_at ON workload_metrics (at);
CREATE INDEX node_metrics_at ON node_metrics (at);

-- Where alerts are sent.
CREATE TABLE alert_channels (
    id           text PRIMARY KEY,
    kind         text NOT NULL CHECK (kind IN ('discord', 'webhook')),
    name         text NOT NULL,
    url          text NOT NULL,
    -- Signs a webhook's body; empty for Discord.
    secret       text NOT NULL DEFAULT '',
    created_at   timestamptz NOT NULL,
    last_sent_at timestamptz,
    last_error   text NOT NULL DEFAULT ''
);

-- Built-in rules that were switched off or on; a rule with no row is on.
CREATE TABLE alert_rules (
    rule    text PRIMARY KEY,
    enabled boolean NOT NULL
);

-- An alert fires when a rule's condition starts and resolves when it ends.
-- key names what it is about, such as a service or node, so the same
-- condition never fires twice at once.
CREATE TABLE alerts (
    id          bigserial PRIMARY KEY,
    rule        text NOT NULL,
    key         text NOT NULL,
    subject     text NOT NULL,
    project     text NOT NULL DEFAULT '',
    environment text NOT NULL DEFAULT '',
    service     text NOT NULL DEFAULT '',
    node_id     text NOT NULL DEFAULT '',
    message     text NOT NULL,
    firing      boolean NOT NULL DEFAULT true,
    started_at  timestamptz NOT NULL,
    resolved_at timestamptz
);
CREATE UNIQUE INDEX alerts_firing ON alerts (rule, key) WHERE firing;
CREATE INDEX alerts_started ON alerts (started_at DESC);

-- The requests each server's proxy took for a workload, one row a minute
-- with any, kept 7 days. latency counts them by response time: a count for
-- each of traffic.Bounds and one for the longer ones. See
-- docs/adr/0073-traffic.md.
CREATE TABLE workload_traffic (
    workload      text NOT NULL,
    at            timestamptz NOT NULL,
    -- A workload that moved was served by two servers in one minute.
    node_id       text NOT NULL REFERENCES nodes (id) ON DELETE CASCADE,
    ok            bigint NOT NULL,
    redirects     bigint NOT NULL,
    client_errors bigint NOT NULL,
    server_errors bigint NOT NULL,
    bytes         bigint NOT NULL,
    latency       bigint[] NOT NULL,
    PRIMARY KEY (workload, at, node_id)
);
CREATE INDEX workload_traffic_at ON workload_traffic (at);

-- What workloads sent each other over their private network, a row a minute
-- for each pair with any, and a row an hour once a week old. The node is the
-- sender's. See docs/adr/0102-traffic-between-apps.md.
CREATE TABLE workload_links (
    workload text NOT NULL,
    peer     text NOT NULL,
    at       timestamptz NOT NULL,
    node_id  text NOT NULL REFERENCES nodes (id) ON DELETE CASCADE,
    bytes    bigint NOT NULL,
    -- TCP connections the workload started.
    opened   bigint NOT NULL,
    PRIMARY KEY (workload, peer, at, node_id)
);
CREATE INDEX workload_links_at ON workload_links (at);

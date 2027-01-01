-- Where each server's workloads were reached last, for the other servers: a
-- slipd that starts again knows it before every server has reported.
CREATE TABLE workload_addresses (
    node_id  text NOT NULL REFERENCES nodes (id) ON DELETE CASCADE,
    workload text NOT NULL,
    address  text NOT NULL,
    PRIMARY KEY (node_id, workload)
);

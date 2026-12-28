CREATE OR REPLACE VIEW environment_nodes AS
    SELECT environment_id, node_id FROM placements WHERE node_id IS NOT NULL
    UNION
    SELECT s.environment_id, m.from_node FROM service_moves m
    JOIN services s ON s.id = m.service_id JOIN nodes n ON n.id = m.from_node
    WHERE m.forwarding;
DROP TABLE failover_parts;
DROP TABLE failovers;

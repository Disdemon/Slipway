-- The builder a build runs on, which keeps its image in its registry. Until
-- now a build ran on its service's node. See docs/adr/0017-registry.md.
ALTER TABLE builds ADD COLUMN node_id text REFERENCES nodes (id) ON DELETE SET NULL;
UPDATE builds b SET node_id = s.node_id FROM services s WHERE s.id = b.service_id;
CREATE INDEX builds_node_active ON builds (node_id) WHERE status IN ('queued', 'running');

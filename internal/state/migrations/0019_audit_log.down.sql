DELETE FROM data_keys WHERE scope = 'audit';
ALTER TABLE data_keys DROP CONSTRAINT data_keys_check;
ALTER TABLE data_keys ADD CONSTRAINT data_keys_check CHECK ((scope = 'settings') = (project_id IS NULL));
DROP TABLE audit_chain;
DROP TABLE audit_log;
DROP FUNCTION audit_log_guard();

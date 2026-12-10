DROP TABLE builds;
ALTER TABLE services DROP COLUMN git, DROP COLUMN git_token, DROP COLUMN webhook_id, DROP COLUMN webhook_secret;
ALTER TABLE nodes DROP COLUMN builder, DROP COLUMN build_cpu_millis, DROP COLUMN build_memory_bytes;

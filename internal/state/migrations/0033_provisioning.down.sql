DROP TABLE IF EXISTS acme_account;
DROP TABLE IF EXISTS wildcard_certs;
ALTER TABLE service_domains DROP COLUMN IF EXISTS proxied;
DROP TABLE IF EXISTS dns_records;
DROP TABLE IF EXISTS dns_settings;
DROP TABLE IF EXISTS cloud_servers;
DROP TABLE IF EXISTS cloud_tokens;

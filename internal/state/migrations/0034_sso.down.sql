ALTER TABLE team_settings DROP COLUMN require_sso;
ALTER TABLE sessions DROP COLUMN method;
DROP TABLE passkeys;
DROP TABLE user_identities;
DROP TABLE sso_providers;

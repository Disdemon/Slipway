ALTER TABLE ai_plans DROP COLUMN requested_token;
ALTER TABLE api_tokens DROP COLUMN expires_at, DROP COLUMN projects, DROP COLUMN read_only;

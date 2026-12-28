DELETE FROM api_tokens WHERE client <> '';
ALTER TABLE api_tokens
    DROP COLUMN client,
    DROP COLUMN renew_hash,
    DROP COLUMN spent_hash,
    DROP COLUMN renew_by;

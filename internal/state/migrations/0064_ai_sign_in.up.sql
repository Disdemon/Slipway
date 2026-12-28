-- AI tools that sign in with an account (ADR-106) are API tokens that are
-- renewed: the token lasts an hour, and the renewal key makes the next one.
-- Keys are stored as the SHA-256 of the secret, never the secret.
ALTER TABLE api_tokens
    -- What the tool calls itself to OAuth. Empty for a token a person made.
    ADD COLUMN client     text NOT NULL DEFAULT '',
    ADD COLUMN renew_hash bytea UNIQUE,
    -- The renewal key before this one. Somebody who shows it again has a copy.
    ADD COLUMN spent_hash bytea,
    ADD COLUMN renew_by   timestamptz;
CREATE INDEX api_tokens_spent ON api_tokens (spent_hash) WHERE spent_hash IS NOT NULL;

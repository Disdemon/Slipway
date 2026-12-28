-- AI tools that sign in with an account (ADR-106) are API tokens that are
-- renewed: the token lasts an hour, and the renewal key makes the next one.
-- Keys are stored as the SHA-256 of the secret, never the secret.
ALTER TABLE api_tokens
    -- What the tool calls itself to OAuth. Empty for a token a person made.
    ADD COLUMN client      text NOT NULL DEFAULT '',
    ADD COLUMN renew_hash  bytea UNIQUE,
    -- A part all renewal keys of one sign-in share. Somebody who shows it with
    -- a key that is not the newest has a copy.
    ADD COLUMN family_hash bytea UNIQUE,
    ADD COLUMN renew_by    timestamptz;

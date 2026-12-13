-- MCP server (ADR-040): API tokens can be narrower than their member, and
-- plans remember the token that proposed them, which cannot approve them.
ALTER TABLE api_tokens
    ADD COLUMN read_only  boolean NOT NULL DEFAULT false,
    ADD COLUMN projects   text[],
    ADD COLUMN expires_at timestamptz;

ALTER TABLE ai_plans ADD COLUMN requested_token text NOT NULL DEFAULT '';

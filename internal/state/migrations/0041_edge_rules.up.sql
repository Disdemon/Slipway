-- Domain rules and maintenance mode (ADR-053).

-- A domain's redirects, basic auth users and response headers. The users'
-- bcrypt password hashes are apart, in auth: nothing shows them.
ALTER TABLE service_domains
    ADD COLUMN rules jsonb,
    ADD COLUMN auth  jsonb;

-- A service's maintenance mode, kept when it is off so that its page and
-- allowlist are there the next time.
ALTER TABLE services ADD COLUMN maintenance jsonb;

-- The template a stack was deployed from, and what its inputs were given:
-- what tells that the template has a newer version since. See
-- docs/adr/0083-app-updates.md.
ALTER TABLE stacks ADD COLUMN template jsonb;

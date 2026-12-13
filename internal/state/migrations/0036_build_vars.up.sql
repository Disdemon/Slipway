-- Variables a build gets, by name: "build" (also at runtime) or
-- "build-only". Names only; the values are the service's variables and
-- secrets. See docs/adr/0049-build-variables.md.
ALTER TABLE services ADD COLUMN build_vars jsonb NOT NULL DEFAULT '{}';
-- Whether a build has variables for the builder to fetch.
ALTER TABLE builds ADD COLUMN variables boolean NOT NULL DEFAULT false;

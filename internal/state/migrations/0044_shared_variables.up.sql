-- Variables every service of an environment can refer to, as
-- ${{shared.NAME}}. The secrets are sealed, as a service's are. See
-- docs/adr/0063-shared-variables.md.
ALTER TABLE environments
    ADD COLUMN shared_env jsonb NOT NULL DEFAULT '{}',
    ADD COLUMN shared_secrets jsonb;

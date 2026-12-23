-- Changes to an environment's services that wait to be reviewed and deployed
-- together. held is sealed, as it can have secrets. See
-- docs/adr/0065-reviewing-changes.md.
ALTER TABLE services ADD COLUMN held jsonb;
ALTER TABLE environments
    ADD COLUMN shared_held jsonb,
    ADD COLUMN review_changes boolean NOT NULL DEFAULT true;

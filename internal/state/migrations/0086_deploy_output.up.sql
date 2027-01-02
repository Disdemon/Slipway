-- What the container of a failed deploy wrote before it was removed.
ALTER TABLE deploys ADD COLUMN output text NOT NULL DEFAULT '';

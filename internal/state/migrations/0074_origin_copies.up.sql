-- When a service's data was last copied from the other platform on its server,
-- and what did not come along. That platform is deleted one day, with the data.
ALTER TABLE service_origins ADD COLUMN copied_at timestamptz, ADD COLUMN copy_note text NOT NULL DEFAULT '';

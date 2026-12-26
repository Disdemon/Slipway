-- Whether a database counts its statements, for its Overview tab (ADR-100).
-- Databases that are there keep running as they are: turning it on restarts
-- them.
ALTER TABLE services ADD COLUMN query_stats boolean NOT NULL DEFAULT false;

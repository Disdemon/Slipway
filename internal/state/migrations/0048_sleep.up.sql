-- How many minutes without a visitor a service waits before it sleeps; 0 for
-- never. See docs/adr/0070-sleeping-apps.md.
ALTER TABLE services ADD COLUMN sleep_after integer NOT NULL DEFAULT 0;

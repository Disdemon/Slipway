-- Websites without a container. See docs/adr/0121-sites-without-a-container.md.

-- The website a build came to, if it did: its folder and how to serve it.
ALTER TABLE builds ADD COLUMN site jsonb;
CREATE INDEX builds_image ON builds (image);

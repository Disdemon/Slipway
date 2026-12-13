-- Watch paths and skip markers (ADR-050): pushes that did not build a
-- service, for the timeline. A service's watch paths are part of its git
-- source.
CREATE TABLE skipped_pushes (
    service_id text NOT NULL REFERENCES services (id) ON DELETE CASCADE,
    commit     text NOT NULL,
    branch     text NOT NULL,
    title      text NOT NULL DEFAULT '',
    reason     text NOT NULL,
    skipped_at timestamptz NOT NULL,
    PRIMARY KEY (service_id, commit)
);
CREATE INDEX skipped_pushes_at ON skipped_pushes (service_id, skipped_at);

-- Where an image was built, kept past its service's builds when another
-- service still runs it: a preview can run its base environment's image.
CREATE TABLE orphaned_images (
    image   text PRIMARY KEY,
    node_id text NOT NULL REFERENCES nodes (id) ON DELETE CASCADE
);

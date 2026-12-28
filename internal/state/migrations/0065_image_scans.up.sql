-- Known holes in images: see docs/adr/0107-image-scanning.md.
CREATE TABLE image_scan_settings (
    singleton  boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    enabled    boolean NOT NULL,
    -- The least severity that stops a deployment, critical or high; empty
    -- stops none.
    stop_at    text NOT NULL DEFAULT '',
    updated_at timestamptz NOT NULL
);

-- What the image of a deploy has. A look that failed leaves what the one
-- before it found.
CREATE TABLE image_scans (
    service_id text NOT NULL REFERENCES services (id) ON DELETE CASCADE,
    deploy     integer NOT NULL,
    image      text NOT NULL,
    -- Docker's ID of the image; empty until a look succeeds.
    image_id   text NOT NULL DEFAULT '',
    holes      jsonb NOT NULL DEFAULT '[]',
    -- How many there are in all, which may be more than holes has.
    total      integer NOT NULL DEFAULT 0,
    -- Counts of holes, without the accepted ones.
    counts     jsonb NOT NULL DEFAULT '{}',
    list_built_at timestamptz,
    scanned_at timestamptz,
    tried_at   timestamptz NOT NULL,
    -- Why the last look failed, if it did.
    error      text NOT NULL DEFAULT '',
    PRIMARY KEY (service_id, deploy)
);

-- Holes someone looked at and chose to live with, for one service.
CREATE TABLE accepted_holes (
    service_id  text NOT NULL REFERENCES services (id) ON DELETE CASCADE,
    hole        text NOT NULL,
    accepted_by text NOT NULL,
    accepted_at timestamptz NOT NULL,
    PRIMARY KEY (service_id, hole)
);

-- Whether a deploy waits for a look at its image: waiting, passed, stopped,
-- skipped, or empty when it never had to.
ALTER TABLE deploys ADD COLUMN scan text NOT NULL DEFAULT '';

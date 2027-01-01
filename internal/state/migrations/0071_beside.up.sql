-- Sharing a server with another platform. See
-- docs/adr/0120-beside-another-platform.md.

-- Domains that lead to DokForge although the other platform still has them.
ALTER TABLE nodes ADD COLUMN switched text[] NOT NULL DEFAULT '{}';

-- What a service was at the other platform, on the server they share: its data
-- is copied from there.
CREATE TABLE service_origins (
    service_id text PRIMARY KEY REFERENCES services (id) ON DELETE CASCADE,
    node_id    text NOT NULL REFERENCES nodes (id) ON DELETE CASCADE,
    platform   text NOT NULL,
    -- The platform's own name for it, and the service of its Compose file.
    name       text NOT NULL,
    part       text NOT NULL DEFAULT '',
    created_at timestamptz NOT NULL
);

-- Cloudflare's cache and tunnels. See docs/adr/0087-cloudflare.md.

-- Whether Cloudflare is asked to store none of a domain's answers.
ALTER TABLE service_domains ADD COLUMN no_cache boolean NOT NULL DEFAULT false;

-- What Cloudflare's cache was last cleared for. version is what the domain
-- answered with then; again_at is when it is cleared once more.
CREATE TABLE cache_clears (
    host       text PRIMARY KEY,
    version    text NOT NULL,
    cleared_at timestamptz NOT NULL,
    again_at   timestamptz
);

-- The domain a server's proxy serves the dashboard at, as its agent says.
ALTER TABLE nodes ADD COLUMN dashboard text NOT NULL DEFAULT '';

-- The servers' tunnels; token is sealed. A tunnel outlives its server here
-- until it is deleted at Cloudflare too.
CREATE TABLE tunnels (
    node_id    text PRIMARY KEY,
    account_id text NOT NULL,
    tunnel_id  text NOT NULL,
    name       text NOT NULL,
    token      text NOT NULL,
    removing   boolean NOT NULL DEFAULT false,
    created_at timestamptz NOT NULL
);

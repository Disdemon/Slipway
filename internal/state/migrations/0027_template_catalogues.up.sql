-- Community template catalogues dokd fetches, with the last good copy of
-- each. See docs/adr/0038-community-templates.md.
CREATE TABLE template_catalogues (
    id         text PRIMARY KEY,
    title      text NOT NULL,
    url        text NOT NULL,
    -- Sent as a bearer token, for a private catalogue; sealed.
    token      text NOT NULL DEFAULT '',
    enabled    boolean NOT NULL DEFAULT true,
    -- DokForge's own catalogue, which can be turned off but not removed.
    builtin    boolean NOT NULL DEFAULT false,
    -- The last index.json that loaded, its ETag, and when it was fetched.
    body       bytea,
    etag       text NOT NULL DEFAULT '',
    fetched_at timestamptz,
    -- The last attempt, and why it failed if it did.
    checked_at timestamptz,
    error      text NOT NULL DEFAULT '',
    created_at timestamptz NOT NULL
);

INSERT INTO template_catalogues (id, title, url, builtin, created_at)
VALUES ('dokforge', 'DokForge community templates',
        'https://raw.githubusercontent.com/Disdemon/DokForge/main/catalogue/index.json', true, now());

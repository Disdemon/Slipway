-- The templates DokForge tests, as CI publishes them between two releases. It
-- can be turned off like the community catalogue. See
-- docs/adr/0123-templates-between-releases.md.
INSERT INTO template_catalogues (id, title, url, builtin, created_at)
VALUES ('dokforge-tested', 'Apps DokForge tests',
        'https://raw.githubusercontent.com/Disdemon/DokForge/tested-templates/tested.json', true, now())
ON CONFLICT (id) DO NOTHING;

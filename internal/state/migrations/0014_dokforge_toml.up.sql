-- dokforge.toml files deployed as stacks, beside Compose files, and the
-- source dok up uploads for their services. See
-- docs/adr/0020-dokforge-toml.md.
ALTER TABLE stacks
    ADD COLUMN kind text NOT NULL DEFAULT 'compose' CHECK (kind IN ('compose', 'dokforge')),
    -- Service name to the digest of the source uploaded for it.
    ADD COLUMN uploads jsonb NOT NULL DEFAULT '{}';

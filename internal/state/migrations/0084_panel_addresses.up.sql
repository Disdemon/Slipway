-- The domains the dashboard has besides the one it was installed with. See
-- docs/adr/0133-the-dashboards-own-address.md.
CREATE TABLE panel_addresses (
    domain     text PRIMARY KEY,
    -- Whether links, webhooks and sign-ins use it. With none, they use the
    -- address DokForge was installed with.
    main       boolean NOT NULL DEFAULT false,
    -- Whether it becomes that by itself, once it was seen to lead here.
    wants_main boolean NOT NULL DEFAULT true,
    created_at timestamptz NOT NULL
);
CREATE UNIQUE INDEX panel_addresses_main ON panel_addresses (main) WHERE main;

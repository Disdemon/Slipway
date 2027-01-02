-- Cloud servers, DNS records and wildcard certificates (ADR-044).

-- A cloud provider's API token, sealed with the settings key.
CREATE TABLE cloud_tokens (
    provider   text PRIMARY KEY,
    token      text NOT NULL,
    updated_at timestamptz NOT NULL
);

-- A server DokForge made at a provider. node_id is set when it joins, and
-- kept after the node is removed until the server is destroyed.
CREATE TABLE cloud_servers (
    id            text PRIMARY KEY,
    provider      text NOT NULL,
    provider_id   text NOT NULL DEFAULT '',
    name          text NOT NULL UNIQUE,
    region        text NOT NULL,
    size          text NOT NULL,
    image         text NOT NULL,
    monthly       double precision NOT NULL DEFAULT 0,
    currency      text NOT NULL DEFAULT '',
    ipv4          text NOT NULL DEFAULT '',
    ipv6          text NOT NULL DEFAULT '',
    status        text NOT NULL,
    message       text NOT NULL DEFAULT '',
    join_token_id text NOT NULL DEFAULT '',
    node_id       text UNIQUE,
    destroy_after timestamptz,
    created_at    timestamptz NOT NULL,
    updated_at    timestamptz NOT NULL
);

-- The Cloudflare API token, sealed.
CREATE TABLE dns_settings (
    singleton  boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    token      text NOT NULL,
    updated_at timestamptz NOT NULL
);

-- The DNS records DokForge created; it changes no others.
CREATE TABLE dns_records (
    host       text NOT NULL,
    type       text NOT NULL,
    content    text NOT NULL,
    zone_id    text NOT NULL,
    record_id  text NOT NULL,
    proxied    boolean NOT NULL DEFAULT false,
    created_at timestamptz NOT NULL,
    PRIMARY KEY (host, type, content)
);

-- Whether a domain's records go through Cloudflare's proxy.
ALTER TABLE service_domains ADD COLUMN proxied boolean NOT NULL DEFAULT false;

-- A wildcard certificate dokd issues; key_pem is sealed. auto marks one
-- added for a preview domain.
CREATE TABLE wildcard_certs (
    name       text PRIMARY KEY,
    auto       boolean NOT NULL DEFAULT false,
    cert_pem   text NOT NULL DEFAULT '',
    key_pem    text NOT NULL DEFAULT '',
    not_after  timestamptz,
    issued_at  timestamptz,
    status     text NOT NULL DEFAULT 'pending',
    message    text NOT NULL DEFAULT '',
    next_try   timestamptz,
    created_at timestamptz NOT NULL
);

-- The ACME account's key, sealed.
CREATE TABLE acme_account (
    singleton  boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    key_pem    text NOT NULL,
    created_at timestamptz NOT NULL
);

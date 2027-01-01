-- Public access to databases: a TCP port DokForge picks, the IPv4 networks
-- allowed to connect, and the database's TLS certificate, whose key is
-- sealed with the project's key. The certificate is kept while the port is
-- off. See docs/adr/0036-public-databases.md.
ALTER TABLE services
    ADD COLUMN public_port integer UNIQUE CHECK (public_port BETWEEN 20000 AND 29999),
    ADD COLUMN public_allow text[] NOT NULL DEFAULT '{}',
    ADD COLUMN public_cert text NOT NULL DEFAULT '',
    ADD COLUMN public_key text NOT NULL DEFAULT '';

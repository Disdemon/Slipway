-- Sign-ins for the registries of private images. address is a registry such
-- as ghcr.io, or a part of one such as ghcr.io/acme; the password is sealed.
-- See docs/adr/0071-registry-sign-ins.md.
CREATE TABLE registry_logins (
    id         text PRIMARY KEY,
    address    text NOT NULL UNIQUE,
    username   text NOT NULL,
    password   text NOT NULL,
    created_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL
);

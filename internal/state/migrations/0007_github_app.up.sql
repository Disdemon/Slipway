-- One GitHub App per DokForge, made from a manifest; see ADR-011.
CREATE TABLE github_app (
    singleton      boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    app_id         bigint NOT NULL,
    slug           text NOT NULL,
    name           text NOT NULL,
    html_url       text NOT NULL,
    owner          text NOT NULL,
    client_id      text NOT NULL,
    client_secret  text NOT NULL,
    private_key    text NOT NULL,
    webhook_secret text NOT NULL,
    created_at     timestamptz NOT NULL
);

-- The accounts the app is installed on.
CREATE TABLE github_installations (
    id                   bigint PRIMARY KEY,
    account              text NOT NULL,
    account_type         text NOT NULL,
    repository_selection text NOT NULL,
    suspended            boolean NOT NULL DEFAULT false,
    created_at           timestamptz NOT NULL
);
CREATE UNIQUE INDEX github_installations_account ON github_installations (lower(account));

-- The GitHub deployment a build reports to, if any.
ALTER TABLE builds ADD COLUMN github_deployment bigint;

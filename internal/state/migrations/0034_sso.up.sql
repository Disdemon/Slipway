-- Single sign-on and passkeys (ADR-045).

-- An identity provider members sign in with: google, github, or one
-- OpenID Connect provider. client_secret is sealed with the settings key.
-- join_domains and join_orgs let people who are not members yet join on
-- their first sign-in, with join_role, reaching join_projects, or every
-- project when it is empty.
CREATE TABLE sso_providers (
    id                text PRIMARY KEY CHECK (id IN ('google', 'github', 'oidc')),
    name              text NOT NULL DEFAULT '',
    client_id         text NOT NULL,
    client_secret     text NOT NULL,
    issuer            text NOT NULL DEFAULT '',
    trust_email       boolean NOT NULL DEFAULT false,
    join_domains      text[] NOT NULL DEFAULT '{}',
    join_orgs         text[] NOT NULL DEFAULT '{}',
    join_role         text NOT NULL DEFAULT 'viewer' CHECK (join_role IN ('developer', 'viewer')),
    join_projects     text[] NOT NULL DEFAULT '{}',
    updated_at        timestamptz NOT NULL
);

-- An account at a provider, linked to a member at its first sign-in by its
-- verified email; later sign-ins find the member by subject.
CREATE TABLE user_identities (
    provider     text NOT NULL REFERENCES sso_providers (id) ON DELETE CASCADE,
    subject      text NOT NULL,
    user_id      text NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    email        text NOT NULL,
    created_at   timestamptz NOT NULL,
    last_used_at timestamptz NOT NULL,
    PRIMARY KEY (provider, subject)
);
CREATE INDEX user_identities_user ON user_identities (user_id);

-- A WebAuthn credential that signs a member in. credential is the
-- library's JSON: public key, signature count and flags.
CREATE TABLE passkeys (
    id           bytea PRIMARY KEY,
    user_id      text NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    name         text NOT NULL,
    credential   jsonb NOT NULL,
    created_at   timestamptz NOT NULL,
    last_used_at timestamptz
);
CREATE INDEX passkeys_user ON passkeys (user_id);

-- How a session signed in: password, passkey, or sso:<provider>.
ALTER TABLE sessions ADD COLUMN method text NOT NULL DEFAULT 'password';

ALTER TABLE team_settings ADD COLUMN require_sso boolean NOT NULL DEFAULT false;

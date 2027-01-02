-- Saved connections to GitLab, Gitea and Forgejo hosts and Bitbucket Cloud
-- workspaces: an access token for the repo picker, webhooks, commit statuses
-- and comments. See docs/adr/0035-git-hosts.md.
CREATE TABLE git_connections (
    id text PRIMARY KEY,
    provider text NOT NULL CHECK (provider IN ('gitlab', 'gitea', 'bitbucket')),
    -- base_url is the host's web address, such as https://gitlab.com or
    -- https://example.com/git, without a trailing slash.
    base_url text NOT NULL,
    -- workspace is the Bitbucket workspace the token belongs to; '' elsewhere.
    workspace text NOT NULL DEFAULT '',
    -- account is who the token acts as, for display.
    account text NOT NULL DEFAULT '',
    token text NOT NULL,
    webhook_secret text NOT NULL,
    created_at timestamptz NOT NULL,
    UNIQUE (base_url, workspace)
);

-- The webhooks DokForge added to repositories through a connection, so it adds
-- each once and removes them when the connection goes.
CREATE TABLE git_connection_hooks (
    connection_id text NOT NULL REFERENCES git_connections (id) ON DELETE CASCADE,
    repository text NOT NULL,
    hook_id text NOT NULL,
    PRIMARY KEY (connection_id, repository)
);

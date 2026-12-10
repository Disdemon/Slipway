-- Preview environments. See docs/adr/0009-preview-environments.md.

-- state.PreviewSettings as JSON for a project whose pull requests get
-- previews; NULL while previews are off.
ALTER TABLE projects ADD COLUMN preview_settings jsonb;

-- A preview is a project of its own, linked to its parent and the pull
-- request it is for.
CREATE TABLE previews (
    project_id  text PRIMARY KEY REFERENCES projects (id) ON DELETE CASCADE,
    -- A parent cannot be deleted while it has previews.
    parent_id   text NOT NULL REFERENCES projects (id),
    -- owner/name of the repository, and the pull request's number in it.
    repository  text NOT NULL,
    pr          integer NOT NULL CHECK (pr > 0),
    -- The pull request's head branch and commit, as of the last update.
    branch      text NOT NULL,
    commit      text NOT NULL,
    title       text NOT NULL DEFAULT '',
    url         text NOT NULL DEFAULT '',
    author      text NOT NULL DEFAULT '',
    -- The pull request comment Slipway keeps up to date, once posted.
    comment_id  bigint,
    created_at  timestamptz NOT NULL,
    updated_at  timestamptz NOT NULL,
    expires_at  timestamptz NOT NULL,
    UNIQUE (parent_id, repository, pr)
);

CREATE INDEX previews_expires_at ON previews (expires_at);

-- Builds of a preview's services.
ALTER TABLE builds DROP CONSTRAINT builds_trigger_check;
ALTER TABLE builds ADD CONSTRAINT builds_trigger_check
    CHECK (trigger IN ('change', 'push', 'manual', 'preview'));

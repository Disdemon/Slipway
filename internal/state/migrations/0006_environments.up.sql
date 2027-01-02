-- Environments, variable references and secrets (ADR-010), and preview
-- environments (ADR-009).

-- Every project has a production environment; services live in one.
CREATE TABLE environments (
    id         text PRIMARY KEY,
    project_id text NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    name       text NOT NULL,
    created_at timestamptz NOT NULL,
    UNIQUE (project_id, name)
);

INSERT INTO environments (id, project_id, name, created_at)
SELECT 'env_' || substr(md5(id), 1, 16), id, 'production', created_at FROM projects;

ALTER TABLE services
    ADD COLUMN environment_id text REFERENCES environments (id) ON DELETE RESTRICT,
    -- The name the service runs under on its node: <project>-<service> in
    -- production, <project>-<environment>-<service> elsewhere.
    ADD COLUMN workload       text,
    -- Secret variables, never returned by the API or copied.
    ADD COLUMN secrets        jsonb NOT NULL DEFAULT '{}',
    -- The variables the container gets, references resolved, as of the
    -- latest deploy. NULL for a service not deployed since this migration.
    ADD COLUMN resolved_env   jsonb;

UPDATE services s SET environment_id = e.id, workload = p.name || '-' || s.name
FROM environments e, projects p
WHERE e.project_id = s.project_id AND e.name = 'production' AND p.id = s.project_id;

ALTER TABLE services
    ALTER COLUMN environment_id SET NOT NULL,
    ALTER COLUMN workload SET NOT NULL,
    ADD CONSTRAINT services_workload_key UNIQUE (workload),
    DROP CONSTRAINT services_project_id_name_key,
    ADD CONSTRAINT services_environment_id_name_key UNIQUE (environment_id, name);

-- state.PreviewSettings as JSON for a project whose pull requests get
-- previews; NULL while previews are off.
ALTER TABLE projects ADD COLUMN preview_settings jsonb;

-- A preview is an environment made for a pull request.
CREATE TABLE previews (
    environment_id text PRIMARY KEY REFERENCES environments (id) ON DELETE CASCADE,
    project_id     text NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    -- owner/name of the repository, and the pull request's number in it.
    repository     text NOT NULL,
    pr             integer NOT NULL CHECK (pr > 0),
    -- The pull request's head branch and commit, as of the last update.
    branch         text NOT NULL,
    commit         text NOT NULL,
    title          text NOT NULL DEFAULT '',
    url            text NOT NULL DEFAULT '',
    author         text NOT NULL DEFAULT '',
    -- The pull request comment DokForge keeps up to date, once posted.
    comment_id     bigint,
    created_at     timestamptz NOT NULL,
    updated_at     timestamptz NOT NULL,
    expires_at     timestamptz NOT NULL,
    UNIQUE (project_id, repository, pr)
);

CREATE INDEX previews_expires_at ON previews (expires_at);

-- Builds of a preview's services.
ALTER TABLE builds DROP CONSTRAINT builds_trigger_check;
ALTER TABLE builds ADD CONSTRAINT builds_trigger_check
    CHECK (trigger IN ('change', 'push', 'manual', 'preview'));

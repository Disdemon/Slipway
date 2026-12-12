-- Teams and roles: Owner, Admin, Developer and Viewer, project limits, a
-- temporary password to change at first sign-in, and the rule that
-- everyone must use two-factor sign-in. See docs/adr/0031-teams-and-roles.md.

-- There has only ever been one owner; make sure of it before the index.
UPDATE users SET role = 'admin'
WHERE role = 'owner' AND id <> (SELECT id FROM users WHERE role = 'owner' ORDER BY created_at, id LIMIT 1);
ALTER TABLE users DROP CONSTRAINT users_role_check;
ALTER TABLE users ADD CONSTRAINT users_role_check CHECK (role IN ('owner', 'admin', 'developer', 'viewer'));
CREATE UNIQUE INDEX users_one_owner ON users (role) WHERE role = 'owner';

ALTER TABLE users
    -- Set by an Admin's temporary password; cleared by the member's own.
    ADD COLUMN must_change_password boolean NOT NULL DEFAULT false,
    -- False limits a Developer or Viewer to the projects in member_projects.
    ADD COLUMN all_projects boolean NOT NULL DEFAULT true;

CREATE TABLE member_projects (
    user_id    text NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    project_id text NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    PRIMARY KEY (user_id, project_id)
);
CREATE INDEX member_projects_project ON member_projects (project_id);

CREATE TABLE team_settings (
    singleton    boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    require_totp boolean NOT NULL DEFAULT false,
    updated_at   timestamptz NOT NULL
);

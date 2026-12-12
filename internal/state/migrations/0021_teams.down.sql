DROP TABLE team_settings;
DROP TABLE member_projects;
ALTER TABLE users DROP COLUMN all_projects, DROP COLUMN must_change_password;
DROP INDEX users_one_owner;
-- Members go; only the owner was possible before.
DELETE FROM users WHERE role <> 'owner';
ALTER TABLE users DROP CONSTRAINT users_role_check;
ALTER TABLE users ADD CONSTRAINT users_role_check CHECK (role IN ('owner'));

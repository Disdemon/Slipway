-- Files that outlive what they were made for. See
-- docs/adr/0131-data-outlives-what-it-was-made-for.md.

-- The databases that were deleted, whose files are still on a server. A
-- database made on those files needs the passwords they were made with.
CREATE TABLE left_databases (
    id          text PRIMARY KEY,
    project_id  text NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    environment text NOT NULL,
    name        text NOT NULL,
    database    jsonb NOT NULL,
    spec        jsonb NOT NULL,
    -- Sealed with the project's key, as services.secrets.
    secrets     jsonb NOT NULL,
    -- The server with the files; null once that was removed.
    node_id     text REFERENCES nodes (id) ON DELETE SET NULL,
    -- The volume's name in the environment.
    volume      text NOT NULL,
    deleted_at  timestamptz NOT NULL
);
CREATE INDEX left_databases_project ON left_databases (project_id, environment);

-- Passwords a database was told to take, until it is known that it did.
-- Sealed like secrets. needs_data is set while the next deploy must find its
-- files on the server, rather than begin with none.
ALTER TABLE services ADD COLUMN pending_passwords jsonb;
ALTER TABLE services ADD COLUMN needs_data boolean NOT NULL DEFAULT false;

-- used_volumes began empty. Without what runs now, and what the audit log says
-- was deleted before, a new database could still get an older one's files.
INSERT INTO used_volumes (volume, project, environment)
SELECT p.name || CASE WHEN e.name = 'production' THEN '' ELSE '-' || e.name END || '-' || (v ->> 'name'), p.name, e.name
FROM services s
JOIN environments e ON e.id = s.environment_id
JOIN projects p ON p.id = s.project_id
CROSS JOIN LATERAL jsonb_array_elements(CASE WHEN jsonb_typeof(s.spec -> 'volumes') = 'array' THEN s.spec -> 'volumes' ELSE '[]'::jsonb END) v
WHERE NOT EXISTS (SELECT 1 FROM previews pv WHERE pv.environment_id = e.id)
ON CONFLICT DO NOTHING;
INSERT INTO used_volumes (volume, project, environment)
SELECT DISTINCT ON (1) project || CASE WHEN environment IN ('', 'production') THEN '' ELSE '-' || environment END || '-' || target || '-data',
    project, coalesce(nullif(environment, ''), 'production')
FROM audit_log
WHERE action = 'service.delete' AND status BETWEEN 200 AND 299 AND project <> '' AND target <> ''
ON CONFLICT DO NOTHING;

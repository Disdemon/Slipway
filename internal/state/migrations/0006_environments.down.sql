-- Back to one set of services per project: services outside production go.
DELETE FROM builds WHERE trigger = 'preview';
ALTER TABLE builds DROP CONSTRAINT builds_trigger_check;
ALTER TABLE builds ADD CONSTRAINT builds_trigger_check
    CHECK (trigger IN ('change', 'push', 'manual'));

DROP TABLE previews;
ALTER TABLE projects DROP COLUMN preview_settings;

DELETE FROM services s USING environments e WHERE e.id = s.environment_id AND e.name <> 'production';

ALTER TABLE services
    DROP CONSTRAINT services_environment_id_name_key,
    ADD CONSTRAINT services_project_id_name_key UNIQUE (project_id, name),
    DROP COLUMN resolved_env,
    DROP COLUMN secrets,
    DROP COLUMN workload,
    DROP COLUMN environment_id;

DROP TABLE environments;

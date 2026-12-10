DELETE FROM builds WHERE trigger = 'preview';
ALTER TABLE builds DROP CONSTRAINT builds_trigger_check;
ALTER TABLE builds ADD CONSTRAINT builds_trigger_check
    CHECK (trigger IN ('change', 'push', 'manual'));

-- The previews' projects and services stay, as ordinary projects.
DROP TABLE previews;
ALTER TABLE projects DROP COLUMN preview_settings;

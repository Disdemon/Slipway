UPDATE builds SET trigger = 'manual' WHERE trigger = 'link';
ALTER TABLE builds DROP CONSTRAINT builds_trigger_check;
ALTER TABLE builds ADD CONSTRAINT builds_trigger_check
    CHECK (trigger IN ('change', 'push', 'manual', 'preview'));
CREATE OR REPLACE FUNCTION remember_deployed_image() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF coalesce(NEW.spec->>'image', '') <> '' AND NEW.spec->>'image' NOT LIKE 'dokforge.local/%' THEN
        INSERT INTO deployed_images (image, last_deployed_at)
        VALUES (NEW.spec->>'image', NEW.created_at)
        ON CONFLICT (image) DO UPDATE
        SET last_deployed_at = greatest(deployed_images.last_deployed_at, EXCLUDED.last_deployed_at);
    END IF;
    RETURN NEW;
END
$$;
ALTER TABLE services
    DROP COLUMN deploy_link_id, DROP COLUMN deploy_link_secret,
    DROP COLUMN deploy_link_created_at, DROP COLUMN deploy_link_used_at;

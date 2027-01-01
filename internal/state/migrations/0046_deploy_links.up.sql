-- A service's deploy link: an address that deploys it when something posts to
-- it. The secret is sealed. See docs/adr/0067-deploy-links.md.
ALTER TABLE services
    ADD COLUMN deploy_link_id text UNIQUE,
    ADD COLUMN deploy_link_secret text,
    ADD COLUMN deploy_link_created_at timestamptz,
    ADD COLUMN deploy_link_used_at timestamptz;

ALTER TABLE builds DROP CONSTRAINT builds_trigger_check;
ALTER TABLE builds ADD CONSTRAINT builds_trigger_check
    CHECK (trigger IN ('change', 'push', 'manual', 'preview', 'link'));

-- A deploy may name the exact version of its image, which is what the server
-- then has: remembered so that the server may delete it one day.
CREATE OR REPLACE FUNCTION remember_deployed_image() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    img text := NEW.spec->>'image';
BEGIN
    IF coalesce(img, '') <> '' AND img NOT LIKE 'dokforge.local/%' THEN
        IF coalesce(NEW.spec->>'digest', '') <> '' AND position('@' IN img) = 0 THEN
            img := img || '@' || (NEW.spec->>'digest');
        END IF;
        INSERT INTO deployed_images (image, last_deployed_at)
        VALUES (img, NEW.created_at)
        ON CONFLICT (image) DO UPDATE
        SET last_deployed_at = greatest(deployed_images.last_deployed_at, EXCLUDED.last_deployed_at);
    END IF;
    RETURN NEW;
END
$$;

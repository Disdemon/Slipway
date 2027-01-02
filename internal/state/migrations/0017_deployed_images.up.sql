-- Every image a deploy has named, besides the ones DokForge built (whose
-- names say they are DokForge's). Nodes may delete these images when nothing
-- uses them, even after the service that deployed one is gone. See
-- docs/adr/0025-image-cleanup.md.
CREATE TABLE deployed_images (
    image            text PRIMARY KEY,
    last_deployed_at timestamptz NOT NULL
);

INSERT INTO deployed_images (image, last_deployed_at)
SELECT spec->>'image', max(created_at)
FROM deploys
WHERE coalesce(spec->>'image', '') <> '' AND spec->>'image' NOT LIKE 'dokforge.local/%'
GROUP BY 1;

CREATE FUNCTION remember_deployed_image() RETURNS trigger LANGUAGE plpgsql AS $$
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

CREATE TRIGGER deploys_remember_image AFTER INSERT ON deploys
FOR EACH ROW EXECUTE FUNCTION remember_deployed_image();

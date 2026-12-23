-- Each member's inbox (ADR-068): what they have read. What the inbox lists
-- is kept elsewhere: alerts, plans and the newest release.
ALTER TABLE users
    -- Everything up to here is read. A new member, and everyone at this
    -- upgrade, starts with an empty inbox.
    ADD COLUMN inbox_read_to timestamptz NOT NULL DEFAULT now();

CREATE TABLE inbox_read (
    user_id text NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    -- The item, such as alert:12.
    item    text NOT NULL,
    read_at timestamptz NOT NULL,
    PRIMARY KEY (user_id, item)
);

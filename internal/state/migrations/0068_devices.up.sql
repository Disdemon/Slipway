-- Browsers and phones that get notifications (ADR-115). The endpoint, an
-- address at the browser's push service, and the keys messages to it are
-- encrypted with are sealed with the settings key.
CREATE TABLE devices (
    -- Made of the endpoint, so a browser can tell which one it is.
    id         text PRIMARY KEY,
    user_id    text NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    name       text NOT NULL,
    endpoint   text NOT NULL,
    keys       text NOT NULL,
    -- What it is told of: alerts, approvals and updates.
    wants      text[] NOT NULL,
    created_at timestamptz NOT NULL,
    -- The last message that was taken, and what went wrong since.
    sent_at    timestamptz,
    error      text NOT NULL DEFAULT '',
    -- The push service says the browser's address is no more.
    gone       boolean NOT NULL DEFAULT false
);
CREATE INDEX devices_user ON devices (user_id);

-- The key pair push services know this DokForge by. private_key is sealed.
CREATE TABLE push_key (
    singleton   boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    public_key  text NOT NULL,
    private_key text NOT NULL
);

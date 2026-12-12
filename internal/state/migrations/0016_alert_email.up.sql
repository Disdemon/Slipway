-- Slack and email alert channels, and the rules each channel gets. See
-- docs/adr/0023-slack-and-email-alerts.md.
ALTER TABLE alert_channels DROP CONSTRAINT alert_channels_kind_check;
ALTER TABLE alert_channels ADD CONSTRAINT alert_channels_kind_check
    CHECK (kind IN ('discord', 'webhook', 'slack', 'email'));
ALTER TABLE alert_channels
    -- An email channel's addresses; empty for the others.
    ADD COLUMN recipients text[] NOT NULL DEFAULT '{}',
    -- The rules the channel gets; NULL is every rule.
    ADD COLUMN rules text[];

-- The one SMTP server alert emails go through.
CREATE TABLE smtp_settings (
    singleton    boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    host         text NOT NULL,
    port         integer NOT NULL,
    -- starttls, tls (implicit, usually port 465) or none.
    security     text NOT NULL,
    username     text NOT NULL DEFAULT '',
    password     text NOT NULL DEFAULT '',
    from_address text NOT NULL,
    updated_at   timestamptz NOT NULL
);

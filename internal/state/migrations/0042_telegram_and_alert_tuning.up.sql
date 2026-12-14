-- Telegram alert channels, and thresholds and durations for the built-in
-- alert rules, set for everyone or for one project. See
-- docs/adr/0054-telegram-and-alert-thresholds.md.
ALTER TABLE alert_channels DROP CONSTRAINT alert_channels_kind_check;
ALTER TABLE alert_channels ADD CONSTRAINT alert_channels_kind_check
    CHECK (kind IN ('discord', 'webhook', 'slack', 'email', 'telegram'));
-- A Telegram channel's chat; its bot token is sealed in secret.
ALTER TABLE alert_channels ADD COLUMN chat_id text NOT NULL DEFAULT '';

-- What an admin changed for a rule; NULL keeps the built-in value.
ALTER TABLE alert_rules
    ADD COLUMN threshold   integer,
    ADD COLUMN for_seconds integer;

-- What a project changed for a rule; NULL keeps what everyone gets.
-- enabled is NULL or false: a project can only switch a rule off.
CREATE TABLE project_alert_rules (
    project_id  text NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    rule        text NOT NULL,
    enabled     boolean CHECK (enabled IS NOT TRUE),
    threshold   integer,
    for_seconds integer,
    PRIMARY KEY (project_id, rule)
);

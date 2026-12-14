DROP TABLE project_alert_rules;
ALTER TABLE alert_rules
    DROP COLUMN threshold,
    DROP COLUMN for_seconds;
DELETE FROM alert_channels WHERE kind = 'telegram';
ALTER TABLE alert_channels DROP COLUMN chat_id;
ALTER TABLE alert_channels DROP CONSTRAINT alert_channels_kind_check;
ALTER TABLE alert_channels ADD CONSTRAINT alert_channels_kind_check
    CHECK (kind IN ('discord', 'webhook', 'slack', 'email'));

DROP TABLE smtp_settings;
DELETE FROM alert_channels WHERE kind IN ('slack', 'email');
ALTER TABLE alert_channels DROP COLUMN recipients, DROP COLUMN rules;
ALTER TABLE alert_channels DROP CONSTRAINT alert_channels_kind_check;
ALTER TABLE alert_channels ADD CONSTRAINT alert_channels_kind_check CHECK (kind IN ('discord', 'webhook'));

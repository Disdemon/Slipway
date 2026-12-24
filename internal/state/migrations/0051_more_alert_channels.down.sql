DELETE FROM alert_channels WHERE kind IN ('teams', 'googlechat', 'mattermost', 'ntfy', 'gotify', 'pushover', 'pagerduty');
ALTER TABLE alert_channels DROP CONSTRAINT alert_channels_kind_check;
ALTER TABLE alert_channels ADD CONSTRAINT alert_channels_kind_check
    CHECK (kind IN ('discord', 'webhook', 'slack', 'email', 'telegram'));

-- More kinds of alert channels. See docs/adr/0082-more-alert-channels.md.
ALTER TABLE alert_channels DROP CONSTRAINT alert_channels_kind_check;
ALTER TABLE alert_channels ADD CONSTRAINT alert_channels_kind_check
    CHECK (kind IN ('discord', 'webhook', 'slack', 'email', 'telegram',
                    'teams', 'googlechat', 'mattermost', 'ntfy', 'gotify', 'pushover', 'pagerduty'));

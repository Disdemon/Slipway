-- What each channel and device is still to be told of an alert, and was
-- told. See docs/adr/0130-alerts-that-arrive.md. Alerts from before have no
-- rows: they were sent, or not, the old way.
CREATE TABLE alert_deliveries (
    id            bigserial PRIMARY KEY,
    alert_id      bigint NOT NULL REFERENCES alerts (id) ON DELETE CASCADE,
    channel_id    text REFERENCES alert_channels (id) ON DELETE CASCADE,
    device_id     text REFERENCES devices (id) ON DELETE CASCADE,
    -- Whether it says that the alert fires, or that it is over.
    firing        boolean NOT NULL,
    -- The AI looks into it, which the message says.
    investigating boolean NOT NULL DEFAULT false,
    attempts      integer NOT NULL DEFAULT 0,
    -- When it is sent, or tried again. Empty once it arrived or was given up.
    next_at       timestamptz,
    sent_at       timestamptz,
    error         text NOT NULL DEFAULT '',
    CHECK ((channel_id IS NULL) <> (device_id IS NULL))
);
CREATE INDEX alert_deliveries_due ON alert_deliveries (next_at) WHERE next_at IS NOT NULL;
CREATE INDEX alert_deliveries_alert ON alert_deliveries (alert_id);

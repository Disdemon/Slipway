-- Services whose number of replicas follows how busy they are. See
-- docs/adr/0086-automatic-scaling.md.
ALTER TABLE services
    -- {min, max, cpu_percent, requests_per_minute}, or null.
    ADD COLUMN autoscale jsonb,
    -- When it was turned on or last changed the number of replicas.
    ADD COLUMN autoscaled_at timestamptz,
    -- The replicas after this one get no more visitors since drain_at, and
    -- go soon.
    ADD COLUMN drain_to integer,
    ADD COLUMN drain_at timestamptz;

-- How Home is arranged for members who have not arranged theirs (ADR-097).
CREATE TABLE home_panels (
    singleton  boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    panels     jsonb NOT NULL,
    updated_at timestamptz NOT NULL
);

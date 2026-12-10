-- The AI provider used for diagnosis, with the user's own key; see ADR-013.
CREATE TABLE ai_settings (
    singleton  boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    provider   text NOT NULL CHECK (provider IN ('anthropic')),
    model      text NOT NULL,
    api_key    text NOT NULL,
    updated_at timestamptz NOT NULL
);

-- Diagnoses of a service, numbered per service. A diagnosis is of a deploy,
-- a build or the service as it is now; it keeps what was sent to the model
-- (after redaction) and what came back.
CREATE TABLE diagnoses (
    service_id     text NOT NULL REFERENCES services (id) ON DELETE CASCADE,
    number         integer NOT NULL CHECK (number > 0),
    subject        text NOT NULL CHECK (subject IN ('deploy', 'build', 'service')),
    subject_number integer NOT NULL DEFAULT 0,
    status         text NOT NULL CHECK (status IN ('running', 'succeeded', 'failed')),
    requested_by   text NOT NULL DEFAULT '',
    prompt         text NOT NULL DEFAULT '',
    result         text NOT NULL DEFAULT '',
    message        text NOT NULL DEFAULT '',
    model          text NOT NULL DEFAULT '',
    input_tokens   integer NOT NULL DEFAULT 0,
    output_tokens  integer NOT NULL DEFAULT 0,
    created_at     timestamptz NOT NULL,
    finished_at    timestamptz,
    PRIMARY KEY (service_id, number)
);

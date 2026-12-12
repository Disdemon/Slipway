-- Two-factor sign-in with authenticator-app codes (TOTP) and one-time
-- recovery codes. See docs/adr/0022-totp.md.
ALTER TABLE users
    ADD COLUMN totp_secret bytea,
    -- The newest 30-second step a code was used for: a code works once.
    ADD COLUMN totp_last_step bigint NOT NULL DEFAULT 0;

CREATE TABLE recovery_codes (
    user_id text NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    -- SHA-256 of the code; codes are random, so a fast hash is enough.
    hash    bytea NOT NULL,
    PRIMARY KEY (user_id, hash)
);

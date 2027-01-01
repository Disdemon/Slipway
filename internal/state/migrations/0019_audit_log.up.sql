-- The audit log: who did what, from where (ADR-028). Each entry's hash is
-- an HMAC, under the audit data key, of the previous entry's hash and its
-- own fields, so an entry changed, removed or slipped in shows when the
-- chain is checked.
CREATE TABLE audit_log (
    seq         bigint PRIMARY KEY,
    at          timestamptz NOT NULL,
    actor_kind  text NOT NULL,
    actor_id    text NOT NULL DEFAULT '',
    actor       text NOT NULL DEFAULT '',
    token       text NOT NULL DEFAULT '',
    address     text NOT NULL DEFAULT '',
    user_agent  text NOT NULL DEFAULT '',
    action      text NOT NULL,
    project     text NOT NULL DEFAULT '',
    environment text NOT NULL DEFAULT '',
    target      text NOT NULL DEFAULT '',
    status      integer NOT NULL DEFAULT 0,
    -- Exactly the JSON that was hashed; jsonb would reorder it.
    details     text NOT NULL DEFAULT '{}',
    prev_hash   bytea NOT NULL,
    hash        bytea NOT NULL
);
CREATE INDEX audit_log_project ON audit_log (project, seq);
CREATE INDEX audit_log_at ON audit_log (at);

-- Entries are never changed. Only pruning past the retention deletes, and
-- it says so for its own transaction.
CREATE FUNCTION audit_log_guard() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'DELETE' AND current_setting('dokforge.audit_prune', true) = 'on' THEN
        RETURN OLD;
    END IF;
    RAISE EXCEPTION 'the audit log is append-only';
END
$$;
CREATE TRIGGER audit_log_guard BEFORE UPDATE OR DELETE ON audit_log
    FOR EACH ROW EXECUTE FUNCTION audit_log_guard();
CREATE TRIGGER audit_log_no_truncate BEFORE TRUNCATE ON audit_log
    FOR EACH STATEMENT EXECUTE FUNCTION audit_log_guard();

-- The newest entry, and where the chain starts after pruning: the last
-- entry pruned, whose hash the oldest one kept chains from.
CREATE TABLE audit_chain (
    singleton  boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    head_seq   bigint NOT NULL DEFAULT 0,
    head_hash  bytea NOT NULL DEFAULT '\x0000000000000000000000000000000000000000000000000000000000000000',
    start_seq  bigint NOT NULL DEFAULT 0,
    start_hash bytea NOT NULL DEFAULT '\x0000000000000000000000000000000000000000000000000000000000000000',
    -- Days entries are kept; 0 keeps them for good.
    retention_days integer NOT NULL DEFAULT 365 CHECK (retention_days = 0 OR retention_days BETWEEN 7 AND 3650)
);
INSERT INTO audit_chain DEFAULT VALUES;

-- The audit data key belongs to no project, like the settings key.
ALTER TABLE data_keys DROP CONSTRAINT data_keys_check;
ALTER TABLE data_keys ADD CONSTRAINT data_keys_check CHECK ((scope IN ('settings', 'audit')) = (project_id IS NULL));

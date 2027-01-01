# ADR-028: Audit log

**Status:** Accepted

## Context

Slipway kept no record of who changed what. Deploy history says what ran,
not who asked for it, and nothing showed sign-ins, settings changes or
reads of secrets. Coolify, Dokploy and Railway's team plans all have an
activity or audit log, and teams (backlog item 15) will need one.

## Decision

**What is recorded.** Every API request that changes something (the routes
are listed in `internal/api/audit.go`, and a test fails if a new one is
missing), sign-ins including failed ones, sign-outs, and the reads that
reveal secrets: a service's webhook secret, a backup download, an audit
export (`eject --with-secrets` is already a write). slipd records what it
does on its own: builds from a push, stacks applied from a push, previews
made, updated, removed and expired, automatic rollbacks, scheduled backups
and audit pruning.

Each entry has the time, who (a user, an API token and its owner, someone
not signed in, or slipd), their address and user agent, the action
(`service.env.set`), the project, environment and target, the HTTP status
(refused requests are recorded too), and details: the request body with
secret values replaced by `[redacted]` (any field whose name looks like a
password, secret, token, key, code, URL or file contents, and a template's
inputs; an object such as a service's secrets keeps its names), and long
strings cut. Of a request about rows, SQL or files the log has only what its
handler names, and its size if it was refused.

**A keyed hash chain.** Entries are numbered without gaps. Each entry's
hash is an HMAC-SHA256 of the previous entry's hash and the entry's own
fields, under the audit data key, which the master key wraps like the
other data keys (ADR-027), so rotation keeps the chain checkable. The
details are stored as the exact JSON that was hashed. `slip audit verify`
and the dashboard's **Check the chain** report the first entry that is
missing, out of place, changed, or not the one the log says it ends with.
A trigger refuses `UPDATE`, `DELETE` and `TRUNCATE` on the table.

**Retention.** Entries are kept for a year by default; the owner can pick
7 to 3650 days, or keep them for good, in Settings or with `slip audit
retention`. Pruning runs hourly, deletes the oldest entries past the
retention in one transaction (the only `DELETE` the trigger lets through),
records where the chain now starts, and adds an `audit.prune` entry.

**Where it shows.** Settings → Audit log, with filters (who, action,
project, time), entry details and CSV/JSON export; an **Activity** tab on
each project; and `slip audit`, `slip audit export`, `slip audit verify`.

## Consequences

- Recording happens after the request, outside its transaction. If writing
  the entry fails, the change stands and slipd logs an error.
- Without the master key, nobody can add, change or remove an entry in the
  middle of the chain unseen. Someone who can write to the database can
  still cut entries off the end, or the start, and move the chain's ends
  to match. Copying the chain's head out of the database (to the backup
  storage, or the system log) would catch that; it is left for later.
- Every write takes the same row lock for a moment, to number its entry.
  That is fine at Slipway's scale, not for thousands of writes a second.
- Who did something is the email at the time; a user who is renamed or
  removed keeps their old entries.

## Alternatives considered

- **Logging only to the system journal.** Easy, but not queryable from the
  dashboard, and lost when the host's logs rotate.
- **A plain SHA-256 chain.** Anyone with database access could rewrite an
  entry and recompute every hash after it.
- **Recording in each handler.** More precise details, but 57 routes to
  keep right; one middleware and a test that covers every route was
  chosen, with slipd's own actions recorded where they happen.

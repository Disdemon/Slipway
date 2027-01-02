# ADR-042: Restore drills and point-in-time recovery

**Status:** Accepted

## Context

The spec lists "automatic restore drills" and "point-in-time recovery for
Postgres" for v1 databases. DokForge backs databases up to S3 (ADR-012), but a
backup nobody has restored is a hope, not a backup:
- a dump can be cut short or empty and still upload;
- a version change can make a dump that no longer loads;
- a credential or grant problem only shows on restore.

And a nightly dump loses up to a day: a bad migration at 16:00 is restored to
last night.

- **Coolify** and **Dokploy** back up on a schedule but never test a restore.
  Neither has point-in-time recovery; users run pgBackRest or WAL-G by hand.
- **Railway** has volume snapshots, and point-in-time recovery only on its
  newer Postgres offering. It does not test restores either.

## Decision

### Restore drills

**What a drill is.** The newest successful backup of a database is restored
into a throwaway container of the database's image, then checked.
- Every engine: Postgres, MySQL, MariaDB, MongoDB and Redis. Volume backups are
  not drilled: there is nothing generic to check a folder of files against.
- When a backup is made, the node counts what the database holds right after
  the dump: tables (or collections, or Redis databases) and rows (documents,
  keys). Each table is counted to at most 1,000,001 rows, so a count stays
  cheap. A count that fails leaves the backup uncounted; the backup itself
  still succeeds.
- The drill counts the restored copy the same way. It passes when the number
  of tables is the same, the copy is not empty if the backup was not, and the
  rows are within 10% (plus 10, for small tables). Rows written between the
  dump and the count make an exact match wrong.
- An optional **check** per database, up to 2,000 characters: SQL, a mongosh
  expression or a Redis command, run against the copy. It passes when its
  first line is `t`, `true` or a number above 0, such as
  `SELECT count(*) FROM orders WHERE created_at > now() - interval '2 days'`.

**Where and when.** On the database's own server, so the backup does not
cross the network twice and the image is already pulled.
- Daily by default, in the hour after 04:00 UTC; weekly, or only when asked,
  and the hour, per database.
- The copy has no network, 1 CPU and 1 GiB of memory, a password of its own,
  and is removed with its volumes when the drill ends. A drill that finds a
  copy left by a crash removes it first.
- Drills are rows in the backups table (`kind = 'drill'`, `restore_of` the
  backup), so they share the one-job-per-database rule, the timeout and the
  history. The newest 60 per database are kept.

**What a failure does.** The database's badge turns red and the **Restore
drill failed** alert fires, until a drill passes. AI investigation (ADR-039)
picks it up like any alert. The dashboard shows "Restore verified 3 hours ago"
from the newest drill that passed.

### Point-in-time recovery

**DokForge ships the write-ahead log itself.** No pgBackRest or WAL-G in the
image; the stock `postgres` image is kept.
- Turning it on restarts the database with `wal_level=replica`,
  `archive_mode=on`, `archive_timeout=60` and an `archive_command` that copies
  each segment into a spool volume. The copy goes through a temporary name, so
  a half-written segment is never shipped; a segment already there with the
  same bytes is fine, a different one is an error. The command fails while
  the spool holds more than 5 GiB, so a long outage of the bucket stops
  Postgres from recycling the log instead of filling the disk silently.
- The agent looks at each spool every 15 seconds, gets presigned URLs from
  dokd, uploads each segment gzipped, removes it from the spool, and reports
  what it shipped. The bucket's keys stay on dokd, as for backups.
- A **base backup** (`pg_basebackup -Ft -X none`) runs every night, and again
  15 minutes after one fails. The node reads where it starts in the log from
  its `backup_label`.
- Retention defaults to 7 days, from 1 to 35. The newest base backup from
  before the window is kept, with the log after it, so the window's start is
  always reachable.

**The window.** From the end of the oldest kept base backup to the newest
shipped segment, or, when nothing waits in the spool, to a minute before the
last time it was empty: with `archive_timeout=60` nothing older can be
unshipped.

**Restoring.** Into a **new database beside the old one**, never over it.
- The user picks a time in the window (or the newest) and a name. DokForge makes
  a new database with the old one's passwords, settings and variables, which
  does not run until its volume is filled.
- A helper container unpacks the base backup into the new volume and adds the
  log segments it needs, `recovery.signal` and the recovery settings. Postgres
  then replays to the time and promotes itself.
- **Switch** rewrites `${{old.…}}` references in the environment's other
  services to the new database and redeploys them. The old database stays
  until it is removed, so the switch can be undone by hand.
- The existing in-place restore from a nightly backup stays.

**Alerts.** **Point-in-time recovery behind** fires when a segment has waited
15 minutes to reach the bucket, or the newest base backup failed.

## Consequences

- Every database gets a daily proof that its backup restores, at the cost of
  one restore's CPU and disk per day on its server.
- A drill catches a dump that is empty, cut short or no longer loads, and the
  user's own check catches data that should be there and is not.
- Point-in-time recovery costs a restart to turn on, a spool volume, and the
  log's size in the bucket (roughly the database's write volume). With
  `archive_timeout=60`, a quiet database ships a 16 MiB segment a minute at
  most; gzip shrinks a mostly empty segment to a few KiB.
- Restoring into a new database means two databases run for a while; the user
  removes the old one.
- A restore to a time far from a base backup replays many segments; more than
  4,000 is refused with a message to pick a time nearer one.

## Alternatives considered

- **pgBackRest or WAL-G in a custom image.** More features (parallel restore,
  delta backups), but DokForge would ship and patch its own Postgres images,
  and their S3 credentials would live on every database server.
- **Restore in place.** Simpler, but a mistake in picking the time loses data
  for good; the new-database way keeps both.
- **Drill on a separate server.** Tests the network path too, but moves every
  backup across the mesh daily and needs a spare server.
- **Exact row counts.** Wrong for any database written during the dump.

# ADR-119: Looking after a database

**Status:** Accepted

## Context

DokForge made databases, backed them up and tested the backups, but four jobs that come up later
were left to the owner and a console: a new password, a login for a colleague who should only
look, a newer major version, and many apps on few connections. Each goes wrong easily by hand,
and the version is the worst: PostgreSQL cannot read the files of an older major version, so
[ADR-012](0012-databases.md) refused the change.

## Decision

**A new password is changed in both places.** `POST …/password` makes one, sets it inside the
database, and then in its variables, which starts the database and everything that refers to it
again. If the second part fails, the first is undone. Services that have the password typed in are
named before, since they would keep the old one. Redis and the MongoDB replica key need nothing
inside: they read theirs when they start. A database restored to a time before the change gets
the present password once it runs.

**Look-only logins live in the database only.** DokForge makes `NAME_readonly`, shows its address
once, and keeps nothing. The database itself lists who can sign in. PostgreSQL grants
`pg_read_all_data`, which needs version 15 or newer, as before that anybody could make tables. MySQL
and MariaDB grant reading on the app's database, MongoDB its `read` role. Redis forgets logins when
it starts again, so it has none here. DokForge removes only logins it made.

**A newer version runs beside the old one** as a helper service with a volume of its own, on the
same server. Its own tools read the old database: `pg_dump`, `mysqldump` or `mariadb-dump`, and for
Redis replication. The old data is never written to, except the switch that pauses writes.

1. *Practice.* All of it is copied while the database runs as always, then counted and thrown away.
   A move needs one that worked in the last 7 days. It shows whether it works and how long it takes.
2. *Move.* The database refuses writes, the data is copied and compared, and DokForge looks whether
   anything was written after all. Only then the service takes the new version and the new volume.
3. *Way back.* The old volume stays until somebody deletes it. Going back takes that volume again,
   without what was written since; the newer data then stays the same way.

Anything that fails before the switch is undone and leaves the old version running. If the new one
does not start after it, the old volume and version come back by themselves. Everything is in
`database_upgrades`, so dokd may stop at any moment and go on after. Automatic rollback of deploys
is off meanwhile, as it knows nothing of volumes. The move needs free disk for a second copy.
Point-in-time recovery starts afresh, since a log cannot cross versions.

**The connection pool is a service.** PgBouncer runs as `NAME-pool` in transaction mode, with 20
connections to the database and 1,000 from apps. Apps that take `DATABASE_URL` by reference are
switched to `${{NAME-pool.POOL_URL}}`, one by one, and back when it is removed.

## Consequences

- Writes stop for as long as the copy takes. For a large database that can be long; the practice
  says how long before anybody decides.
- Settings made by hand inside the database, such as `ALTER SYSTEM`, do not come along.
- MongoDB is left out: its data names the host it runs on. It moves up one major version in place,
  or into a new database with **Copy data**.
- A database with a second copy on another server has to give that up for the move.
- Through the pool, what needs the same connection for longer than a transaction does not work:
  `LISTEN`, session settings and session locks. The dashboard says so before.
- The commands run against real databases in CI. No large database and no app of a user was moved yet.

## Alternatives considered

- **`pg_upgrade`.** Fast, but needs the programs of both versions in one image and works on the only
  copy of the files, or on a hard-linked one that the old version may not use again.
- **Logical replication**, for seconds without writes instead of minutes. It leaves out sequences and
  changes of tables, and wants a primary key on every table: too many ways to be nearly right.
- **Keeping the passwords of look-only logins**, to show them again. One more secret to protect, for
  something that is made anew in a moment.
- **A pool built into every database.** Most apps have their own and gain nothing.

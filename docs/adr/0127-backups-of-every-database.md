# ADR-127: Backups of every database on a server

- **Status:** Accepted
- **Date:** 2026-12-31

## Context

A database service is a whole database server, and apps make more databases on it than the
one Slipway made for them. Moving in from another server copies all of them. But backups,
restores and drills knew only the app's own database, and nothing said so: someone who
moved in with five had a backup of one.

A look through the same code found more ways for a backup to be missing without anyone
hearing of it. They are decided here too.

## Decision

### A backup holds every database

Before a dump the agent asks the server which databases it has, and dumps all but the
engine's own. In PostgreSQL an empty `postgres` and templates are left out, as when moving
in. The backup records the names, and the list shows them.

| | One database | Several |
|---|---|---|
| PostgreSQL | its dump, as before | a tar archive with a dump for each |
| MySQL, MariaDB | SQL, as before | the same SQL, naming all of them |

**Why not one dump of everything for PostgreSQL:** `pg_dumpall` writes plain SQL, which
cannot be restored in one transaction per database, and would bring back users with their old
passwords, the one Slipway signs in with among them.

**Old backups stay good.** The agent looks at what is in the file, not at its name or age.
An agent from before this would load an archive of several wrongly, so slipd refuses to give
it one and says to upgrade the server. MySQL's and MariaDB's SQL it restores as it is.

**A restore does each database by itself.** One that fails leaves the others restored, and
the message says which did what. A database that is gone is made again.

**Users are not in a backup.** As when moving in, everything belongs to the database's own user.
Rights of other users come back while those users exist. If one does not, PostgreSQL would
refuse the whole dump, so it is loaded without rights and the message says so.

**A drill counts all databases**, in the backup and in the copy, and compares the sums.
Upgrades to a new major version use the same count, and already copied every database.

### A backup that fails is tried again, and heard of

- A small upload is sent again after a network fault, as the parts of a large one were.
- A scheduled backup that failed is made again half an hour later, up to three times. Before, a
  fault of a second cost the whole day.
- The **backup_failed** alert covers volume backups. A new one, **control_plane_backup**, covers
  the backups of Slipway itself: the last one failed, or there was none for 48 hours.
- The six hours a backup may take count from when its server began it. Waiting for others on
  the same server was held against it.

### Point-in-time recovery knows what is missing

The agent removed a log segment from the server once it was in the bucket, and then told slipd. If
that message was lost, nobody knew of the segment: restores stopped there, and the dashboard still
promised every minute. Now the agent removes segments only after slipd has written them down.

slipd also checks that the names of the segments follow each other. Where one is missing, the times
up to the next base backup are shown as not restorable and are refused, and a new base backup is
made at once. That holds for gaps from before this too, and for turning recovery off and on.

### A restore of files survives a restart

A volume restore is written down before it touches the files. An agent that starts again in the
middle keeps the service stopped and runs the restore again, once it has reached slipd. Before, it
started the service on half the files.

### Nothing is left behind

Dumps, downloads and log segments that an agent was working on when it stopped are removed when it
starts again. So are half-fetched agent binaries, and on slipd half-sent uploads over an hour old.

## Consequences

- A backup of several PostgreSQL databases needs room on the server for the compressed backup and
  the largest dump.
- The name of an archive of several still ends in `.dump.gz`: it is chosen before the server is
  asked.
- The databases of one backup are dumped one after the other, so they are not from the same instant.
  Each is consistent in itself. MySQL's and MariaDB's are from one instant.
- Each database on a server makes its backups longer. There is no way yet to leave one out.
- A server whose agent is older goes on backing up only the app's database until it is upgraded. Its
  backups name no databases.

# ADR-012: Databases and backups

- **Status:** Accepted
- **Date:** 2026-12-09

## Context

Slipway could already run a database as an image with a volume, but the user
had to know the image, its data directory, its variables and its port, make
up a password, and work out backups alone. Dokploy, Coolify, Easypanel and
Railway all make databases a kind of service with backups to S3. Step 4 of the
plan was databases as a built-in service type. The user chose:

- PostgreSQL, MySQL and Redis first, all built the same way, so MariaDB and
  MongoDB can follow.
- Backups to S3-compatible storage, scheduled and on demand, with restore.
- Copied environments and previews get a new, empty database; copying data,
  masked, comes later.

## Decision

### A database is a service with a `database` setting

A service gets `database: {engine, version, backup, keep}`. It is still a
service: it has a spec, deploys, variables, a node and a private host name.
When it is saved, Slipway fills its spec from the engine:

| Engine   | Image (default)  | Data volume `data` at          | Port | URL variable   |
|----------|------------------|--------------------------------|------|----------------|
| postgres | `postgres:17`    | `/var/lib/postgresql/data` (18+: `/var/lib/postgresql`) | 5432 | `DATABASE_URL` |
| mysql    | `mysql:8.4`      | `/var/lib/mysql`               | 3306 | `DATABASE_URL` |
| redis    | `redis:7.4`      | `/data` (append-only file on)  | 6379 | `REDIS_URL`    |

- A TCP health check on the port, so deploys wait until it takes connections.
  Its volume makes deploys stop-first (ADR-006), so two containers never share
  the data.
- Plain variables for the user and database name (`app`), which can be
  changed.
- **Passwords as secrets**, 32 random letters and digits, made when the
  service is made. They are never shown by the API, and cannot be removed;
  changing one changes the variable, not the password inside the data.
- The URL variable, built from references (ADR-010):
  `postgresql://${{db.POSTGRES_USER}}:${{db.POSTGRES_PASSWORD}}@${{db.SLIPWAY_PRIVATE_HOST}}:5432/${{db.POSTGRES_DB}}`.
  Another service sets `DATABASE_URL=${{db.DATABASE_URL}}`, and deploys again
  if it changes.
- Redis gets its password from the environment through a short start script,
  so it is not on a command line.

A database stays one when saved without the setting, so editing its variables
works as for any service. Its image follows its version and cannot be set by
hand. Its engine cannot change, and neither can Postgres's major version:
the data on disk would not load.

A database has no public port unless an Admin opens one (ADR-036). Only
services in its environment reach it otherwise.

### Copies and previews

An environment copy or a preview gets the database with the same engine and
version, an empty volume, **new passwords** and no backup schedule. The new
passwords are made before the copy's variables are resolved, so references to
them resolve. A preview made again for a new push keeps the passwords it had,
matching the data already in its volume.

### Backup storage

One S3-compatible bucket per Slipway: endpoint, region, bucket, a folder
prefix, path-style for MinIO and others, and an access key. Saving it first
writes and deletes `.slipway-check`, so mistakes show at once. The secret key
is stored in Postgres like other secrets and never returned.

Slipway signs requests itself with AWS Signature Version 4 (`internal/s3`,
tested against AWS's published example), so it needs no SDK.

### Backups run on the database's node

A backup or restore is a job in the node's desired state, like a build
(ADR-007):

1. slipd records it (`backups` table) and bumps the node.
2. The agent's backup runner runs one at a time. For a backup it runs the dump
   **inside the database's container** with `docker exec`, reading the
   credentials from the container's own environment, and gzips the output to a
   temporary file:
   - Postgres: `pg_dump --format=custom`
   - MySQL: `mysqldump --single-transaction --routines --triggers --events`,
     as root, through a client options file
   - Redis: `redis-cli --rdb`
3. It then asks slipd for the object's URL (`GetBackupURL`). slipd answers
   with a **presigned URL** for that one object, valid for an hour, and only
   for an active job of that node. The agent PUTs the file. The node never
   holds the bucket's keys.
4. It reports the outcome and size, and the job leaves the desired state.

A restore downloads its backup through a presigned GET, unzips it, copies it
into the container (Docker's archive API), and loads it:

- Postgres: `pg_restore --clean --if-exists --no-owner --single-transaction`.
- MySQL: the dump is fed to `mysql`.
- Redis: the dump is placed as `slipway-restore.rdb` in the volume, and the
  container is started again. The start script loads it with the append-only
  file off, then turns that file on, which rewrites it from what was loaded.

A database runs one backup or restore at a time. A job its node has not
finished within six hours fails.

### Schedules and retention

`backup` is hourly, daily or weekly. Every minute slipd queues a backup for
each database whose last scheduled backup is that old. After a scheduled
backup succeeds, slipd deletes from the bucket the scheduled backups beyond
the newest `keep` (7 by default) and forgets them. Backups made by hand are
never removed. A dashboard or `slip backups download` link is a presigned URL
that works for 15 minutes.

Objects are named `<prefix><project>/<environment>/<service>/<time>-<n>.<ext>.gz`,
so the bucket can be browsed and restored by hand without Slipway.

### Where it shows

- API: `database` on `PUT .../services/{name}`;
  `GET|POST .../services/{name}/backups`; `POST .../backups/{n}/restore`;
  `GET .../backups/{n}/download`; `GET|PUT|DELETE /api/v1/backup-storage`.
- CLI: `slip db create`, `slip backups [now|restore --yes|download|storage]`.
- Control Center: **Create → Database**; a **Database** tab with the
  connection reference, the schedule, backups, restore and download; a
  **Backup storage** card in Settings.

## Consequences

- A database takes one step, and the URL other services need is a reference
  that follows it into every environment.
- Backups survive losing the server, and the nodes never hold storage
  credentials.
- A dump is held on the node's disk, under the agent's data directory, while
  it is uploaded or loaded, and is uploaded with one PUT, so a backup is
  limited to 5 GiB and needs that much free disk. Multipart uploads, and
  streaming, can come later.
- Dumps are logical, not continuous: a restore loses what changed since the
  backup. Point-in-time recovery (WAL archiving) is a later step.
- Deleting a database forgets its backups' records; the objects stay in the
  bucket.
- Backups are not encrypted by Slipway; use the bucket's server-side
  encryption.
- Other services' volumes are backed up through the same table, bucket and
  routes, as archives of their files: see ADR-037.
- The dump and restore commands run in the official images. They were tested
  against a fake Docker and a fake bucket, not against the real images.

## Alternatives considered

- **Giving nodes the bucket's keys.** Simpler, but every node could then read
  and delete every backup. Presigned URLs limit a node to the object it is
  working on, for an hour.
- **Backups on the server's own disk first.** Rejected by the user: a lost
  disk would take the backups with it.
- **A sidecar or a separate backup container.** It would need the database's
  client tools at the right version anyway. The official images already have
  them, and `docker exec` uses them with no extra image.
- **Restoring the latest production backup into previews.** Realistic data,
  but production data would reach every pull request. That waits for masked
  copies.

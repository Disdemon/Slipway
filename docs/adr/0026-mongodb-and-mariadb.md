# ADR-026: MongoDB and MariaDB

**Status:** Accepted

## Context

DokForge's databases ([ADR-012](0012-databases.md)) were PostgreSQL, MySQL
and Redis, built the same way so others could follow. The spec lists
MongoDB, and Dokploy, Coolify and Railway all run it and MariaDB. Compose
files with `mongo` or `mariadb` images ran as plain containers, without
backups.

## Decision

**MongoDB is the official `mongo` image** (8.0 by default), not a
MongoDB-compatible server such as FerretDB: apps and drivers get the real
thing. DokForge only pulls the image, so MongoDB's license (SSPL) does not
touch DokForge.

**Each MongoDB is a one-member replica set, `rs0`.** Transactions and change
streams need a replica set, and Prisma refuses MongoDB without one. The
container's command makes a key file from the generated `MONGO_REPLICA_KEY`
(members of a replica set with users must have one), starts `mongod
--replSet rs0`, and in the background starts the set once the root user,
which the image makes on the first start, can sign in. The member's address
is the service's private host name (`db.shop.internal`), so drivers that
discover the set's members from it reach the database from any service in
the environment. The root user is the app's: `MONGO_URL` is
`mongodb://app:…@db.shop.internal:27017/app?authSource=admin&replicaSet=rs0`.

Backups are `mongodump --archive` of every database. A restore
(`mongorestore --drop`) drops and loads the collections in the backup and
leaves the users, roles and the set's settings alone, so a database keeps
its own credentials when it gets another's backup. A database moves up one
major version at a time, and never down; MongoDB refuses anything else.

**MariaDB comes too.** It is MySQL's pattern with its own image (`mariadb`,
11.8 by default), variables (`MARIADB_USER`, `MARIADB_PASSWORD`,
`MARIADB_ROOT_PASSWORD`, `MARIADB_DATABASE`) and tools (`mariadb-dump`,
`mariadb`). Its `DATABASE_URL` starts with `mysql://`, which drivers and
ORMs know. A MySQL database cannot become MariaDB; make a new one and
restore a dump into it.

**Compose files map them too.** A `mongo` service with
`MONGO_INITDB_ROOT_PASSWORD`, or a `mariadb` service with a root password,
becomes a managed database that keeps those credentials. MariaDB's
`MYSQL_*` variables are renamed to their `MARIADB_*` names. A `mongo`
without a root user runs as written, with a warning, as Redis without a
password does.

## Consequences

- `dok db create --engine mongodb|mariadb`, the dashboard's Create →
  Database, dokforge.toml and Compose files all make them.
- A Docker test in CI runs both images with DokForge's command and
  variables, writes in a transaction, backs up, wipes, restores and
  restarts them.
- On a new MongoDB's first start, the health check (a TCP connect) can pass
  a second or two before the replica set takes writes; drivers retry.
- The member address is the private host name, so a MongoDB's data, moved
  by hand into a service with another name, needs its set reconfigured.

## Alternatives considered

- **Standalone MongoDB.** Simpler, but no transactions or change streams,
  which Prisma and many apps need.
- **`localhost` as the member's address, with `directConnection=true` in
  the URL.** Works with DokForge's URL, but apps that connect with their own
  URL discover the member `localhost:27017` and fail.
- **FerretDB.** Apache-licensed and stored in Postgres, but some MongoDB
  features and drivers behave differently.

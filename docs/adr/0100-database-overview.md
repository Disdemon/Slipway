# ADR-100: A database opens on how it is doing

- **Status:** Accepted
- **Date:** 2026-12-25

## Context

A database's page opened on its deployments, which rarely change. What people
come for was spread over three tabs or missing: is it healthy, is the data
safe, where do apps reach it, and which queries make it slow. The engines
count all of that themselves.

## Decision

- Databases get an **Overview** tab, and open on it. File storage does not:
  Garage has no queries, and its Storage tab says the rest.
- **The database is asked, nothing is installed.** Its own client runs in its
  container, as for the Data tab: `pg_stat_statements` and the statistics views
  in PostgreSQL, `performance_schema` in MySQL and MariaDB, `serverStatus` and
  the server log in MongoDB, `INFO` and `SLOWLOG` in Redis. Nothing is stored:
  the page asks when it is open, and every 30 seconds.
- **Values stay in the database.** PostgreSQL, MySQL and MariaDB replace them
  with placeholders. Of MongoDB's log only the names of fields are read, and of
  Redis' only the command and its key with the numbers taken out. What runs now
  is shown as it was sent, so it may have values.
- **Counting is a setting where it needs a start option**: PostgreSQL's library
  and MariaDB's performance schema. New PostgreSQL databases have it on. For
  those that exist it stays off until someone turns it on, because that is a
  restart and an upgrade must not cause one. MariaDB's needs memory a small
  server misses, so it is off for new ones too. MySQL has it on by default.
- The flags are added last to the command that starts the database, after those
  for TLS (ADR-036) and point-in-time recovery (ADR-042). A command that already
  picks its libraries is left alone.
- `pg_stat_statements` shows all databases of a server from any of them, so its
  extension is made in the one named `postgres`. The app's own database, its
  dumps and the Data tab never see it.
- DokForge's own looks, dumps and changes of tables are left out of the list.
- `GET .../data/health` is for Developers and up, like the Data tab, because
  queries say a lot about an app. Viewers see the backups and the address.

## Consequences

- PostgreSQL uses a few MB more memory and a little time per query for counting.
- MongoDB and Redis only note what is slow, over 100 ms and 10 ms, and forget
  old entries. The page says so.
- A database that is down shows an error in place of its numbers, and the rest
  of the page still works.
- What was counted starts over when a database restarts uncleanly, and, for
  MySQL and MariaDB, at every restart.

# ADR-061: Seeing and changing what is in a database

- **Status:** Accepted
- **Date:** 2026-12-22

## Context

To look at a row, people had to open the console and write SQL, or open the
database to the internet and connect a desktop program. Most looks are small:
did the order arrive, is the flag set, why is this value empty.

## Decision

**A database has a Data tab**: its tables, their rows with a filter, sorting
and pages, a form for one row, and a place to write SQL. MongoDB and Redis can
be looked at; they are changed in the console.

**The database's own client does the work, in its container**, through the
same path as the console (ADR-032). DokForge does not connect to the database
itself: it would need a driver for each engine, a route into the network of
every project, and the password, which only the container needs to know now.
Agents need no update. The cost is a client start for each request, which is a
fraction of a second.

**Values never become SQL.** Names are quoted and checked against the table's
real columns. Text goes to MySQL and MariaDB as hexadecimal and to PostgreSQL
as a literal with its quotes doubled; numbers must look like numbers. A query
someone writes is split into statements first, and the client's own commands,
such as `\!`, which would run a program in the container, are refused.

**A query only reads until someone allows changes.** The database enforces it
with a read-only transaction, so that it does not depend on DokForge
understanding the SQL. The choice is not remembered.

**One row at a time, by its primary key.** A table without one is shown but not
edited, because nothing tells its rows apart. An update or delete needs the
whole key, so it can match one row at most, and says so when that row is gone.

**It cannot hurt the database much.** A request may take 15 seconds, waits a
short time for a lock, and reads at most 50 rows for a page and 500 for a
query. Long values are cut to 4,000 characters in lists. Counting stops at
100,000 rows.

**Developers and Admins only**, as with the console, which shows the same. The
audit log has who looked at which table, which row and columns changed, and
each query with likely secrets taken out. It does not have the values of rows,
nor what someone filtered by.

## Consequences

- It works for databases DokForge runs, not for others.
- An image without a shell or the engine's own client has no Data tab that
  works. The official images have both.
- Binary columns are shown but not edited.
- Someone who runs a query with a secret in an unusual form leaves it in the
  audit log, as in the console.

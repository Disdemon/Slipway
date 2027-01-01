---
title: Databases
description: Run PostgreSQL, MySQL, MariaDB, MongoDB and Redis, connect services to them, browse and change their data, change passwords, and move to a newer version.
sidebar: { order: 10 }
---

Slipway runs PostgreSQL, MySQL, MariaDB, MongoDB and Redis as a kind of service. It picks the image, the data volume and the health check, generates the passwords as secrets, and gives the database a connection URL that other services refer to.

## Create a database

```sh
slip db create --project shop --backup daily db                  # PostgreSQL, the default
slip db create --project shop --engine mysql --version 8.4 db2   # or mariadb, mongodb, redis
```

`--engine` is one of `postgres`, `mysql`, `mariadb`, `mongodb` or `redis`. `--backup hourly|daily|weekly` sets a backup schedule and `--keep N` how many backups to keep. See [Backups and restores](/guides/backups-and-restores/).

In the Control Center, **Create → Database** does the same.

What Slipway sets up for you:

- A data volume, and a TCP health check, so a deploy waits until the database takes connections.
- The user and database name as plain variables (`app`), which you can change.
- Passwords as secrets: 32 random letters and digits. They are never shown by the API and cannot be removed. To change them, see [Logins](#logins).
- A connection URL variable built from references to those secrets.

A database's engine cannot change. Its version can: see [Move to a newer version](#move-to-a-newer-version).

### Engines

- **MariaDB** works like MySQL. Its `DATABASE_URL` starts with `mysql://`, which drivers and ORMs know. A MySQL database cannot become MariaDB: make a new one and restore a dump into it.
- **MongoDB** is the official `mongo` image, run as a one-member replica set named `rs0`, so transactions and change streams work. A database moves up one major version at a time, never down.
- **Redis** keeps its data with the append-only file on. Its password comes from the environment, not a command line.

## Connect a service

Another service in the same environment refers to the database's URL variable:

```sh
slip env set --project shop web 'DATABASE_URL=${{db.DATABASE_URL}}'   # REDIS_URL for Redis, MONGO_URL for MongoDB
```

The URL variable is `DATABASE_URL` for PostgreSQL, MySQL and MariaDB, `REDIS_URL` for Redis and `MONGO_URL` for MongoDB. When the database's value changes, the services that refer to it deploy again.

You can also build a URL yourself from the database's variables and its private host:

```sh
slip run --name web --image you/web \
  -e 'DATABASE_URL=postgres://app:${{db.POSTGRES_PASSWORD}}@${{db.SLIPWAY_PRIVATE_HOST}}/app'
```

Services reach a database by its private name, such as `db.shop.internal`, over the mesh. See [Servers and the mesh](/operations/security/).

### Copies and previews

A copied environment or a preview gets its own, empty database with the same engine and version, new passwords and no backup schedule. Nothing is copied from production.

## The Overview tab

A database opens on its **Overview** tab:

- **Its numbers**: size, connections and how many it allows, how much it reads from memory instead of the disk, and how long it has run. Redis shows the memory it uses and how often a key was found.
- **Is the data safe?** The last backup, the last restore that was tested, and for PostgreSQL whether you can go back to any minute. What is missing has a button.
- **Connect**: its private address, the variable other services use, and which services use it.
- **Running now**: queries that have run for a second or longer, those that wait for a lock, and transactions somebody left open.
- **Slowest queries**, by the time they took in total or each time. Click one to read all of it. Values are left out.
- **Largest tables**.

PostgreSQL and MariaDB have to be started in a special way to count their queries. New PostgreSQL databases are. For others, choose **Start counting** on the tab: the database restarts for it, which takes a few seconds. MySQL always counts. MongoDB and Redis only note what is slow: over 100 ms and over 10 ms.

Viewers see the backups and the address. The rest is for Developers and Admins.

## The Database tab

A database's **Database** tab in the Control Center shows:

- the services that use it, and those you can connect;
- whether it is open to the internet, and its connection pool;
- who can sign in, and a button for a new password;
- its backup schedule and its backups, with restore and download;
- when a restore was last verified;
- the newer versions it can move to.

## Logins

**Change password** on the **Database** tab gives the database a new one, inside it and in its variables. The database starts again, and so do the services that take the password from its variables. Slipway names those that have it typed in instead, as they would keep the old one: connect them with the variable first.

**Add a look-only login** makes one for a colleague or a reporting tool. It sees all the data of the app's database, also what is added later, and can change nothing. Copy its address when it is shown: Slipway does not keep the password. If it gets lost, remove the login and add it anew. To use it from a computer, [open a public port](#open-a-public-port).

```sh
slip db password --yes db          # new passwords
slip db login add db anna          # makes anna_readonly, and shows its address once
slip db login ls db
slip db login rm db anna_readonly
```

Look-only logins need PostgreSQL 15 or newer. Redis has none, as it forgets them when it starts again. A login is part of the data: restoring the database to an earlier point in time brings back the logins of that time.

## Move to a newer version

Under **New version** on the **Database** tab, choose a version. This works for PostgreSQL, MySQL, MariaDB and Redis.

1. **Practise the move.** The newer version starts beside the database and gets a copy of all the data. Slipway counts it and throws the copy away. The database runs as always. You see whether the move works, and how long the copying takes.
2. **Move.** The database can be read but not written while the data is copied again, for about as long as the practice took. Slipway switches only if everything arrived and nothing was written meanwhile. Then the database starts again on the newer version, with the same address, passwords and logins.
3. **Keep the old data, or delete it.** It stays on the server until you choose **Delete the old data**. Until then **Go back** returns to the older version, with the data as it was when the move began. What was written since is not in it. The old data is on the server the move happened on: if the database runs on another one by now, move it back there first.

```sh
slip db upgrade db                    # the versions it can move to
slip db upgrade --to 18 db            # practise
slip db upgrade --to 18 --move db     # move
slip db upgrade back --yes db         # go back
slip db upgrade clean --yes db        # delete the data that is left over
```

If anything goes wrong before the switch, the database goes on as it was. If the newer version does not start after it, Slipway goes back by itself, and tries again if that does not work the first time.

Before you move:

- Pick a quiet moment. An app that cannot write may show errors for that time.
- The server needs free disk space for a second copy of the data. Slipway checks this first.
- A practice counts for 7 days. After that, practise again.
- Settings you made by hand inside the database, such as `ALTER SYSTEM`, do not come along. Users, their rights and all databases do.
- [Point-in-time recovery](/guides/backups-and-restores/) starts afresh: you cannot restore to a moment before the move. Backups stay, but one made by the newer version may not restore into the older.
- A [second copy on another server](/guides/database-failover/) has to be removed first, and can be added again after.

MongoDB cannot move this way. Create a new database of the newer version, and [copy the data](#copy-one-from-another-server) into it.

## Share connections with a pool

PostgreSQL allows a limited number of connections, 100 unless you changed it, and each uses memory. Many replicas, or an app that opens a connection for each request, can use them up: its log then says “too many clients”.

**Turn on the pool** on the **Database** tab adds PgBouncer as a service named after the database, such as `db-pool`. Up to 1,000 connections from apps share 20 to the database. Choose which apps use it: Slipway changes the variable that has the database's address, and they deploy again.

```sh
slip db pool on db web       # make the pool, and have web use it
slip db pool status db
slip db pool off db          # apps connect to the database itself again
```

Each transaction may get another connection. What needs the same one for longer does not work through the pool: `LISTEN` and `NOTIFY`, session settings, session locks, and some tools that change tables. Let those connect to the database itself. If an app has its own pool and few replicas, it needs no other.

## Keep a second copy on another server

A Postgres database can have a second copy that takes over by itself when its server is lost. See [A database that survives a lost server](/guides/database-failover/).

## Look at and change the data

A database's **Data** tab shows what is in it, without a client on your computer.

- **Tables** are listed on the left with their size. Pick one to see its rows, 50 to a page. Click a heading to sort, or filter by a column.
- **Click a row** to see all of it, change its values or delete it. **Add row** makes a new one. A table needs a primary key for its rows to be changed here.
- **Write a query** runs SQL and shows up to 500 rows, which you can copy as CSV. It only reads until you tick **Allow changes**: the database itself refuses anything else. Each statement takes effect at once, so there is no undo.
- **MongoDB** collections and **Redis** keys can be browsed. Filter documents with JSON such as `{"status": "paid"}`, and keys with a pattern such as `user:*`. Change them in the console.

A request may take 15 seconds. Developers and Admins can use the tab. The audit log keeps who looked at which table, the queries, and which row and columns changed, but not the values.

## Open a console

Open the database's own client, already signed in:

```sh
slip shell --console db      # psql, mysql, mariadb, mongosh or redis-cli
```

The Database tab has a button for the same. Developers and Admins can open a console, and the audit log keeps each line typed. See [Cron jobs, shell and files](/guides/cron-and-shell/).

## Open a public port

A database is private to its environment unless an Admin opens it. Use it for a GUI client, a migration from a laptop, or an app hosted elsewhere.

```sh
slip db public on --allow 203.0.113.7 db     # open it; --allow takes IPv4 addresses and networks
slip db public --cert-out db.crt db          # show the port, and save its TLS certificate
slip db public off db                        # close it
```

- Slipway picks the port, from 20000 to 29999. The port stays the same while the database is open, even if it moves to another server.
- With no `--allow`, any address can connect and the password is the only lock. The dashboard warns about this. With a list, the server's firewall drops everyone else. Only IPv4 is supported.
- Slipway turns on the database's own TLS with a certificate it makes, so `sslmode=require` works. To have a client check the server, trust the certificate you saved with `--cert-out`. The certificate names the private host, not the server's address.
- Opening or closing the port restarts the database. Changing only the allowlist does not.
- Services in the environment keep connecting privately, without TLS.
- Only Admins open or close a port, and the audit log records it. Copies and previews never get a public port.

The same controls are in the **Public access** section of the **Database** tab.

## Copy one from another server

In the **Database** tab, **Copy data**, under **Copy from another server**, brings the data of a database that runs somewhere else, of the same kind. Give its address, port and credentials. The other database is only read. Here, tables with the same names are replaced; in Redis, everything is.

Slipway uses the tools of this database's version, so choose one that is as new as the other or newer. To bring everything from another platform, see [Move in](/guides/moving-in/).

## Delete a database, and have it back

Deleting a database stops it. Its data stays on the server, and Slipway keeps its passwords.

- A new database of the same name starts empty. It never gets the data of the one before. This is also so with `slip up` and Compose files.
- To have the deleted one back, choose **Bring it back** under **Create → Database**, or:

```sh
slip db left --project shop                       # deleted databases whose data is still there
slip db left use --project shop db                # have it back
slip db left use --project shop --as db-old db    # beside a new one that is called db
```

It comes back with its version, settings and passwords, on the server the data is on. If that server was removed from Slipway and joined again, name it with `--node`.

Deleting the project deletes the passwords too, and removing a preview deletes its data. So does destroying the server. Make a backup first if you may need the data.

## Learn more

- [File storage](/guides/file-storage/), for uploads and pictures
- [ADR-012: Databases and backups](/adr/0012-databases/)
- [ADR-026: MongoDB and MariaDB](/adr/0026-mongodb-and-mariadb/)
- [ADR-036: Public database access](/adr/0036-public-databases/)
- [ADR-032: Container shell](/adr/0032-container-shell/)
- [ADR-131: Data outlives what it was made for](/adr/0131-data-outlives-what-it-was-made-for/)
- [ADR-119: Looking after a database](/adr/0119-database-care/)

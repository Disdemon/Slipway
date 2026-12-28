---
title: Databases
description: Run PostgreSQL, MySQL, MariaDB, MongoDB and Redis, connect services to them, browse and change their data, and open a public port.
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
- Passwords as secrets: 32 random letters and digits. They are never shown by the API and cannot be removed.
- A connection URL variable built from references to those secrets.

A database's engine cannot change, and neither can PostgreSQL's major version.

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
- its backup schedule and its backups, with restore and download;
- when a restore was last verified;
- the Public access section.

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

Slipway uses the tools of this database's version, so choose one that is as new as the other or newer. To bring a whole Dokploy or Coolify server, see [Move in](/guides/moving-in/).

## Learn more

- [File storage](/guides/file-storage/), for uploads and pictures
- [ADR-012: Databases and backups](/adr/0012-databases/)
- [ADR-026: MongoDB and MariaDB](/adr/0026-mongodb-and-mariadb/)
- [ADR-036: Public database access](/adr/0036-public-databases/)
- [ADR-032: Container shell](/adr/0032-container-shell/)

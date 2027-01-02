---
title: A database that survives a lost server
description: Keep a second copy of a Postgres database on another server. It takes over by itself when the first server is lost.
sidebar: { order: 10 }
---

A database normally runs on one server. If that server is lost, your apps wait until it is back, or until you restore a backup. With a second copy on another server, the other one takes over by itself, usually within a minute, and nothing that was saved is lost.

## What you need

- **Three connected servers.** Two have a copy. The third is a tie-breaker: it stores nothing, and settles which copy is in charge when the other two cannot reach each other. A small one will do.
- **PostgreSQL 14 or newer**, not a version that ends in `-alpine`.

Servers close to each other work best. What an app saves is on both servers before the database says so, which takes the time of a message there and back.

## Turn it on

Open the database's **Database** tab, and under **Second copy** choose **Add a second copy**. Pick the servers, or keep the ones offered. Or run:

```sh
dok failover on --project shop db
dok failover on --project shop --second srv-2 --third srv-3 db   # choose the servers
```

This happens in three steps:

1. The servers get ready. The database runs as before.
2. The database **starts again once**, as the main copy.
3. Its data is copied to the other server while it runs.

If the database does not come up as the main copy, DokForge starts it again as it was and says why.

Your apps change nothing: they connect to the same address as before.

## What happens when a server is lost

| Lost | |
|---|---|
| **The one with the main copy** | The other copy takes over, usually within a minute. Apps lose their connection and connect again. |
| **The one with the second copy** | Saving can wait for up to about half a minute. Then the database goes on with one copy. |
| **The tie-breaker** | Nothing changes for your apps. |
| **Two of the three** | Nothing can be saved until one of them is back. |

A server that comes back joins in again by itself. The main copy stays where it is.

If the server does not come back, choose another one on its card, or run `dok failover replace --project shop --lost srv-2 db`. Leave `--lost` out for a server you removed from DokForge.

While a database would stop if a server is lost, its page says so. After five minutes the alert **Database without its second copy** (`no_second_copy`) fires.

## Restart or update a server

Before you restart the server with the main copy, choose **Swap copies**, or run `dok failover switch --project shop db`. The other copy becomes the main one within seconds, instead of after half a minute.

## This is not a backup

A table that is deleted by mistake is deleted from both copies. Keep [backups](/guides/backups-and-restores/) on.

## What it does not go together with

- [Point-in-time recovery](/guides/backups-and-restores/#point-in-time-recovery) and a [public port](/guides/databases/#open-a-public-port). Turn these off first.
- A start command of your own that DokForge cannot read as Postgres settings, and tablespaces of your own.
- [Moving](/guides/servers-and-scaling/#move-an-app-to-another-server) the database. Use **Swap copies** instead, or choose another server on the card of one that is lost.
- Previews and copies of an environment: their databases have one copy.
- [`dokforge.toml`](/guides/compose-and-dokforge-toml/): the file does not turn it on or off.

The database sees connections as coming from a proxy, not from your apps, and other apps in the same environment can reach the service that counts the votes. That service has no data of yours, but an app that was broken into could disturb it.

## Remove it

**Remove second copy**, or `dok failover off --project shop db`. The database starts again once, alone, on the server of the main copy. The other server keeps the files of its copy. They are in the Docker volume with the database's name; delete it there when you are sure.

## Read more

- [ADR-109: A second copy of a Postgres database](/adr/0109-database-failover/)
- It is built on [Patroni](https://patroni.readthedocs.io), [etcd](https://etcd.io) and [HAProxy](https://www.haproxy.org).

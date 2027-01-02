# ADR-109: A second copy of a Postgres database, with Patroni

**Status:** Accepted

## Context

An app can run on several servers ([ADR-034](0034-replicas.md)), a database on one. When
that server is lost, every app that uses it stops until the server is back or a backup is
restored, and what was saved since the backup is gone.

Two copies that take over from each other are easy to get wrong. The worst outcome is not
a database that is down, but two that both think they are the main one and take different
writes.

## Decision

**Patroni does it, not us.** It is MIT-licensed, widely used for this, and does the hard
part: it keeps the copies in step, decides which one leads, and rewinds an old main copy
so that it can follow. It needs a place to vote: etcd, with a keeper on each of three
servers. HAProxy leads apps to the main copy. All three come from the package archives of
Debian and PostgreSQL. The agent makes an image with them from the official Postgres image
the database runs on already, on the server itself, so there is no image of ours to trust
or update.

**Three servers, two copies.** With two servers, neither can tell a lost neighbour from a
cut cable. The third has no data, only a vote.

**No write is lost that was confirmed.** Patroni's synchronous mode: the database says
"saved" once both servers have it. If the second copy is gone, Patroni goes on with one,
after up to about half a minute in which writes wait.

**dokd does not decide who leads.** Patroni does, also while dokd is down. dokd follows:
it reads from the agents which copy leads, and makes that one the database's server, for
the console, backups and metrics. It uses Patroni's count of leaders (the timeline), so
that a late report of an old leader changes nothing.

**Apps keep the name.** Each server of the environment runs a small proxy that has the
database's name, and asks both copies which one leads. The copies have names of their own.

**Turned on and off for a database that exists.** The keepers and images come first, while
the database runs as before. Then it starts again once, as the first copy, on the files it
has. If it does not come up, DokForge puts it back as it was and says why. Turning it off
first keeps the other copy from taking over, then starts the database alone.

**Deploys go one copy at a time.** The second gets a change first, and the main one waits
until it is in step again.

**An alert when it would not work now:** `no_second_copy`, after five minutes. A safety net
nobody checks is worth little.

## Consequences

- Postgres 14 and newer, on the Debian images. Not the Alpine ones: Patroni is not packaged
  there for each Postgres version.
- Taking over takes about half a minute, up to a minute. Patroni waits 30 seconds before it
  believes that a main copy is gone, so that a short hiccup changes nothing.
- Each write waits for a trip to the other server and back.
- Losing two of the three servers stops writes, even if a copy is left.
- The keepers have no password inside the environment's private network. An app that was
  broken into could disturb the voting. It cannot read data that way.
- The database sees the proxy's address, not the app's.
- It does not go together yet with point-in-time recovery, a public port, moving, tables in
  tablespaces of their own, a start command of one's own, or previews. DokForge refuses those
  with a reason. It is not part of `dokforge.toml`.
- After turning it off, the other server keeps the files of its copy.
- It is no backup. A table that is dropped is dropped on both.
- Making the image needs the package archives to be reachable once on each server.
- Other databases have their own ways to do this, and are for later.
- CI tries it for real on each pull request: with the containers alone on Postgres 15 and
  18, and with DokForge on four servers, where an app saves rows all the while. In the first
  run writes went on 36 seconds after the main copy's server was lost, and every confirmed
  row was there at the end.

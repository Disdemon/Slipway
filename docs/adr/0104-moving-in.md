# ADR-104: Moving in from another platform

- **Status:** Accepted
- **Date:** 2026-12-27

## Context

Most people who try DokForge run something already, often Dokploy or Coolify.
Doing it all again by hand, app by app and variable by variable, is why they
stay. Both have an API that tells an admin everything we need.

What we know of those APIs comes from reading their source at Dokploy v0.32
and Coolify v4.x in December 2026. The tests use answers written after that
source.

## Decision

- **DokForge reads, and never writes.** Only GET requests go to the old server.
  It keeps running, so going back is always possible.
- **The key is used for one reading and not kept.** What was read, secrets
  included, stays in dokd's memory for an hour, the last four readings at most.
  The dashboard gets names, counts and notes, never a value. The key does not
  follow a redirect to another host.
- **One model for both.** `internal/movein` turns either platform into the same
  projects, environments and items. An item is an app, a database or a Compose
  file. Only `internal/controlplane/movein.go` makes things of it, with the
  calls the dashboard uses, so every rule of those holds.
- **Say what will be different before making anything.** DokForge looks whether it
  can read each repository, and works each Compose file out as if it applied it.
  What it would leave out is a note beside the item.
- **References in place of copies.** Apps there find each other by the names of
  containers, which do not exist here. DokForge replaces those names in variables
  with `${{service.DOKFORGE_PRIVATE_HOST}}`, and passwords of databases that move
  in too with a reference to the secret. Databases keep their passwords.
- **What cannot be made as it was fails safe.** Schedules arrive turned off. A
  domain whose password cannot be set is left out, not opened. So is one that
  would switch at once, because DokForge keeps the records at Cloudflare and this
  one has none of its own there, only a wildcard. Folders of the server are not
  mounted.
- **An environment at a time, and again if needed.** What exists already is left
  alone, so a second try makes only what is missing.
- **A stack has variables of its own** (`stacks.variables`, sealed like secrets).
  Both platforms keep a Compose file's `.env` apart from it, and a pasted file had
  no place for one here.
- **A database's data is copied by its own tools**, in the new database's
  container: `pg_dump` and `pg_restore`, `mysqldump`, `mariadb-dump`, `mongodump`,
  and for Redis a moment as the old one's replica. The new image has the right
  version of each. All but Redis save the whole copy first, so an old database
  that cannot be read changes nothing here. The credentials go in through standard
  input, never a command line. This works for any database DokForge can reach, not
  only one that moved in.

- **A certificate as soon as the domain points here.** Caddy tries for a domain
  that does not point here yet less and less often, every six hours after a day.
  The agent looks each minute where the domains without a certificate point, and
  loads the configuration again when that changes, ten minutes apart at least.
  Caddy then asks at once.

## Consequences

- The old database has to be open to other servers while it is copied, which
  neither platform does by default. Its owner opens and closes it.
- What is written to the old database during and after the copy stays there. For a
  real switch the app there has to stop first.
- Files in volumes stay behind.
- Behind a proxy such as Cloudflare's, a domain's addresses do not change when it
  is switched, so its certificate comes at Caddy's next try.
- Changes in either API break the reading of it. It fails with a message and has
  made nothing by then.
- A restart of dokd forgets what was read and ends a copy that runs.

## Alternatives considered

- **An agent on the old server** could copy volumes and closed databases. It would
  be a program with root on a server that people have not decided to leave yet.
- **Reading the old platform's own database** gives everything, but needs a way
  into the server, and its tables change more often than its API.
- **`dok` on the person's computer** would keep the key away from dokd. But the
  dashboard is where people decide, and nobody should need a command for this.

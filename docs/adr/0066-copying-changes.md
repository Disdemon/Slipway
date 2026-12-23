# ADR-066: Copying changes between environments

- **Status:** Accepted
- **Date:** 2026-12-23

## Context

An environment can be made as a copy of another, and from then on the two went
their own ways. Whoever tried a new version, variable or limit in staging had to
remember all of it and type it again in production. Nothing said how the two
differ.

## Decision

**Slipway compares two environments of a project, and copies what is picked.**
The comparison lists, for each service and for the shared variables, what the
target says now and what it would say. Nothing is picked beforehand, because
environments differ on purpose: a log level, an address, a memory limit.

**What is copied waits for review** ([ADR-065](0065-reviewing-changes.md)) when
the dashboard copies it and the target has changes reviewed, as if it had been
typed there. `slip` and the API deploy it at once unless they ask to wait. What
waits in the target already counts as made when comparing, and goes on waiting
if a copy is deployed at once. What waits in the source is not compared.

**Values of secrets are never copied**, as in every other copy
([ADR-010](0010-environments-and-variables.md)). The comparison names those the
target has no value for, and asks for one. It does not say that two secrets
differ: they should.

**A service only the source has is made whole**, by the code that copies an
environment, and starts at once: there is nothing running that it could be held
apart from. Its variables may refer to what the target has already. Shared
variables it uses that the target lacks come with it and do not wait, or it would
start without them; nothing else had them. A service it uses that the target
lacks is pointed out. A database starts empty.

**What only the target has is left alone.** A variable can be taken away, by
picking it by itself; picking all of a service leaves it out. A service is never
removed.

**Some things are each environment's own**, and are neither compared nor copied:
domains, ports open on a server, the server it runs on, replicas, git branches,
the images that builds make, cron jobs and backups. Of a database only the
limits are compared; that the versions differ is said.

**Names follow.** `db.staging.shop.internal` in a value becomes
`db.shop.internal`, so production does not talk to staging's database. Copies of
an environment and previews did this for the older names of containers only, and
now do it for these too.

**All or nothing**, in one transaction. A comparison that is no longer current is
refused, and shown again.

## Consequences

- A new version that a build made is promoted by merging the branch, not by a
  copy: the target builds its own.
- Copying a change that refers to a new service needs that service picked too,
  or nothing is copied and the reason says so.

## Alternatives considered

- **Making the target the same as the source.** It would copy the differences
  that are there on purpose, and remove what production alone needs.
- **Picking everything new beforehand.** One click less, and one way to give
  production staging's address without noticing.
- **Remembering differences that are on purpose, to hide them.** Useful with
  many services. It can be added when someone asks.

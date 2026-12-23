# ADR-063: Shared variables, and duplicating a service

- **Status:** Accepted
- **Date:** 2026-12-22

## Context

A key that five services need was typed five times, and changing it meant five
edits. Making a second service like the first meant filling in its form again.

## Decision

**An environment has shared variables**, plain ones and secrets, that its
services refer to as `${{shared.NAME}}`. They behave as if a service named
`shared` had them, so everything references already do holds: they are resolved
at deploy time, masked where secret, reach builds as secrets, and a change
deploys the services that refer to it.

**A service gets one only by referring to it.** Giving every service all of
them would hand each key to services that have no use for it, and would restart
everything for any change.

**One that is in use cannot be removed**, as with any variable something refers
to.

**They belong to an environment, not the project**, as services' variables do.
Copies and previews get the plain ones. Secrets are never copied (ADR-010).

**The name is reserved** for new services. Where a service is named `shared`
already, `${{shared.NAME}}` keeps meaning that service, and the environment
cannot have shared variables.

**Duplicating a service copies its settings, variables, secrets and access to
its repository** within the environment. Secrets go along, unlike in a copy of
an environment, because whoever can do it could give a service of that
environment a reference to them already. Data, domains, open ports and cron
jobs stay behind: two services cannot answer for one domain, and a job that
runs twice can do harm. A database gets its own passwords and an empty volume.

## Consequences

- `slip export` writes references to shared variables, not the variables. An
  environment needs them before its `slipway.toml` is applied.
- An export to plain Compose has their values, and their secrets as
  `SHARED_NAME` in `.env`.
- A preview is made again from the environment it is of, so its services cannot
  be duplicated.

## Alternatives considered

- **Shared variables of a project**, for all of its environments. Staging would
  hold production's keys, which is what separate environments avoid.
- **Staged changes across services**, so that five edits deploy together. It
  solves another problem, and the five copies of a key remain.

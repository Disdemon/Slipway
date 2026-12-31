# ADR-113: A service can ask that two versions of it never run at once

**Status:** Accepted

## Context

A deploy starts the new container beside the old one and moves traffic once the new one
is healthy ([ADR-006](0006-health-gated-deploys-and-rollback.md)). Only services with host
ports or volumes stop the old one first, because the two could not share those.

Some programs must not run twice, though they share nothing on the server: a chat bot that
answers every message twice, a worker that sends every email twice, a scheduler. The only
way to get that was to give the service a volume it did not need.

## Decision

**A service has a setting, `stop_first`, off by default.** With it, the agent does what it
already does for host ports and volumes: it stops the old container, starts the new one,
and starts the old one again if the new one fails.

**It is not part of what the container runs.** Like the pre-deploy command it is left out
of the spec's hash, so turning it on or off replaces nothing and counts from the next
deploy on.

**It belongs to the service, not to a version.** A rollback keeps it, as it keeps the
domains and the pin. Otherwise the first deploy that failed after it was turned on would
have gone back to a version from before, and turned it off without a word.

**Changing servers goes through a move.** Pinning a service elsewhere tells two servers at
once, and neither waits for the other. That is refused with this setting, as it already is
for a service with files. `slip move` waits until the old server has stopped it.

**An older agent refuses it.** It would leave the setting out and run two. So the agent
says that it knows the setting, and slipd gives an agent that does not say so no version
that has it. The deploy fails and says which server to upgrade.

It can be set in the dashboard, with `slip run --stop-first`, over the API, with
`stop_first` in `slipway.toml`, and with `deploy.update_config.order` in a Compose file.
Moving in from Dokploy reads its update order.

## Consequences

- The app is down during a deploy, for as long as the new version takes to pass its health
  check.
- Replicas are each replaced this way, one after the other. They still run side by side, so
  a program that must run once needs one replica.
- A server that is cut off keeps running what it has. If it is removed from the cluster
  while it still runs, the service starts elsewhere and there are two. No setting on the
  service can prevent that.
- The pre-deploy command runs before the old version stops, so it is beside it.

## Alternatives considered

- **Always stop first.** Every deploy would be an outage.
- **Ask on each deploy.** A push deploys by itself, and nobody is there to ask.
- **A lock the program takes.** That is the better answer for a program that has one, and it
  works across servers. Most do not.

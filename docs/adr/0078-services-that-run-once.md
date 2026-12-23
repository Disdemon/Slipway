# ADR-078: Services that run once, and deploys that wait

- **Status:** Accepted
- **Date:** 2026-12-23

## Context

Many apps come with a small container that prepares something and stops: it
fills a database, makes a storage bucket, or hands a folder to the right user.
The rest of the app starts only when it is done. Slipway kept every service
running, so such a container was started again for ever, and nothing waited for
it. Compose files that say `service_completed_successfully` got a warning, and
the importers of the catalogue left most of those apps out.

A pre-deploy command (ADR-048) covers one case: a command of the app's own
image, before the app. It does not cover another image, or several apps that
wait for the same job.

## Decision

**A service can run once per deploy.** Its deploy has succeeded when it stops
with exit code 0, and has failed when it stops with another or takes too long
(1 hour by default, at most a day). It is started again after a failure as
often as it is told to, up to 20 times, and never otherwise.

- Its container stays, stopped, so that its logs can be read,
  until its next deploy.
- A new deploy stops a run that has not ended, and starts its own.
- `slipd` keeps that a deploy has ended, and tells the agent. So the work is
  not done again because somebody cleaned up stopped containers, or because the
  service moved to another server.
- One that failed is not rolled back: running the old version again would not
  undo what the new one did.
- It has no domains, server ports, replicas or pre-deploy command, and is not a
  database. Slipway refuses those together and says which is in the way.

**A deploy can wait for other services** of its environment. It starts once the
latest deploy of each has succeeded and none is being built. `slipd` decides,
so it works across servers. Until then the old version keeps running.

- If one of them failed, the deploy stays pending and says which. It goes on by
  itself when that one has been deployed well, so an app needs no second push.
- Automatic rollbacks wait for nothing: that version has run before.
- A name that is not there is ignored, as services may be deleted. The settings
  refuse one, and everything refuses a circle.
- Whom a service waits for is no part of what its container is, so changing it
  deploys nothing.

**Compose files say it already.** A service that others wait for to complete
runs once, as does one with `restart: "no"` that has no address and that no
other service depends on. It waits for all it depends on, and the others for
what they say must be healthy or complete. `restart: on-failure` alone does not
say which is meant, so the file can: `x-slipway-run-once: true`.

A server whose agent does not know this would keep the job running for ever, so
it gets neither the job nor a deploy that waits. The deploy fails, and says to
upgrade that server.

## Consequences

- 33 more apps in the catalogue, 643 in all, among them Dify, ERPNext and
  Shopware. They load and are checked like the others, but have not been
  deployed for a test.
- A service with replicas, a volume or a database can wait like any other.
- A job on a schedule (ADR-031) does not wait for other services: it runs at
  its time.
- A Compose file that gives a service 0 replicas now leaves it out. It ran one
  before.

## Alternatives considered

- **Waiting inside the agent.** It would need no word from `slipd`, but only
  works while both services are on one server.
- **Failing the deploy that waits** when what it waits for fails. Then both
  have to be deployed again, in the right order.
- **Order without waiting:** deploy the services of a file one after another.
  It breaks as soon as one of them is deployed alone.

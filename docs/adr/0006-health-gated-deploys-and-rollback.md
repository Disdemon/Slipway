# ADR-006: Health-gated deploys and rollback

- **Status:** Accepted
- **Date:** 2026-12-09

## Context

The spec's second promise is that deploys can't quietly break production:
every deploy is health-checked, traffic only moves to a version that passed,
a failure rolls back on its own, and rollback by hand takes seconds. Until
now the agent started a new container next to the old one and removed the old
one at once. The edge proxy reached workloads by a shared network alias, so
traffic could reach a new container before it answered, or a broken one.

Slice 5 also brings builds from git. This ADR covers deploying a spec, wherever
its image came from. Builds come in their own record.

## Decision

### Deploys

Every change to a service's workload spec is a **deploy**, numbered per
service: 1, 2, 3 and so on. A deploy keeps a copy of the spec, so the history
shows what changed and a rollback has something to return to.

- Changing only a service's domains or pin is not a deploy, because the
  container stays the same. (ADR-010 narrows this: a new first domain
  changes `SLIPWAY_PUBLIC_URL`, so it is a deploy.) The pin decides where the service runs.
- Running a service again with the same spec makes a new deploy only if the
  last one failed. That is how a failed deploy is retried, for example after
  the missing image tag has been pushed.
- The migration gives each existing service deploy 1, still pending. The next
  status report settles it.

A deploy is in one of four states:

- **pending** until its node reports the outcome.
- **succeeded** once the node reports the deploy's spec running and in
  service.
- **failed** once the node reports that the spec could not be pulled, did not
  start, or did not pass its health check.
- **superseded** if a newer deploy came first.

The control plane works the outcome out from the status reports agents already
send. Each workload's report now carries two things:

- the spec hash of the container that is **serving**, which may still be the
  old one;
- the spec hash and deploy number of a rollout that **failed**, with the
  reason.

### Automatic rollback

When a deploy fails and an earlier deploy of the service succeeded, slipd sets
the service back to the spec of the most recent such deploy. It records this
as a new deploy, marked as an automatic rollback of the failed one. The
previous version never stopped serving, so this new deploy succeeds at once.
The service's spec in the control plane then matches what runs again.

The first deploy of a service has nothing to roll back to. It stays failed
until the spec changes or the service is run again.

`slip rollback SERVICE [--to N]` goes back by hand. Without `--to`, it goes to
the newest succeeded deploy older than the current one. It is a deploy like
any other, and health-checked too. Its image is usually still on the node, so
it completes in seconds.

Rollback restores the spec, not the image bits: an image named by a moving
tag such as `:latest` comes back as that tag. Builds from git will name
images by digest.

### Health checks

A service can set a health check: `--health-path /healthz`, `--health-port`,
and `--health-timeout` (60 s by default). The agent probes the new container
from the host, at its address on the `slipway` network, once a second until
the probe passes or the timeout runs out. The container must also still be
running when the probe passes.

| Health check set | Probe | Passes when |
|---|---|---|
| A path | HTTP GET of the path on the port | 2xx or 3xx |
| A port, no path | TCP connect to the port | the connection opens |
| Nothing, and the service has a domain | HTTP GET `/` on the domain's port | any answer below 500 |
| Nothing, and the service publishes ports | TCP connect to the first container port | the connection opens |
| Nothing at all | none | the container still runs after 5 s |

If no port is given, the probe uses the domain's port, or else the first
published container port. The default HTTP check accepts any answer below 500
because many apps answer `/` with 404 and are still healthy. A path set on
purpose must answer 2xx or 3xx.

The agent picks these defaults from the routes in its desired state, not from
the spec. That way, adding a domain does not change the spec hash and restart
the container.

### How the agent rolls out a new spec

**Start first (blue/green):** for services with no published host ports and no
volumes.

1. Pull the image and start the new container next to the old one.
2. Probe the new container until it passes the health check.
3. Point Caddy at the new container: the agent answers Caddy's lookups of
   the route's containers with the new one, and waits 1.5 seconds, past the
   1 second Caddy keeps an answer. Caddy is not reloaded (ADR-005).
4. Stop the old container (SIGTERM, then the stop timeout) and remove it.

If the new container fails, it is removed. The old one never stopped serving,
and Caddy never pointed at the new one.

**Stop first:** for services that publish host ports or mount volumes. Two
containers can't bind the same host port. Two copies of a database must not
open the same data directory.

1. Stop the old container, but keep it.
2. Start the new container and probe it.
3. If it passes, remove the old container. If it fails, remove the new one and
   start the old one again.

This has a short outage, which `slip run` mentions. Domains with no host ports
avoid it.

To make the gate real, **Caddy now dials a container by its name**, not by the
workload alias. The agent knows which container of a workload is serving and
renders that container into the route.

- Workloads keep the alias so services on a node can still reach each other
  by name. During a start-first rollout the alias briefly resolves to both
  containers, so internal traffic is not gated; traffic from the edge is.
  Internal service names with health gating come with the mesh's DNS.
- The agent remembers a failed rollout by spec hash and deploy number, and
  doesn't try it again until the desired state changes. Otherwise it would
  restart a broken version every 10 seconds. After an agent restart it tries
  once more, and fails the same way. A rollout it was stopped in goes on
  ([ADR-126](0126-servers-that-restart-run-long-or-run-busy.md)).

### Interface

- `slip run` waits for the deploy and prints the outcome: succeeded, or failed
  with the reason and what it rolled back to. `--detach` returns at once.
- `slip deploys SERVICE` lists the history.
- `slip rollback SERVICE [--to N]` rolls back.
- `slip ps` shows a deploy that is still in progress.
- The API adds `GET .../services/{name}/deploys` and
  `POST .../services/{name}/rollback`. Each service view carries its latest
  deploy.

## Consequences

- A broken release never takes HTTPS traffic from a working one. This is the
  spec's "a failing health check never sends traffic to the new version" for
  traffic through the edge.
- Health checks run inside the agent's reconcile pass, so a slow rollout holds
  up the rest of that pass on that node: other services' changes and proxy
  updates, for up to the health timeout. Containers that crash are still
  restarted by Docker meanwhile. Running rollouts in the background is a
  follow-up.
- The agent probes containers from the host at their bridge addresses. That
  works on Linux, where nodes run, but not with Docker Desktop.
- Services with host ports or volumes get stop-first deploys with a short
  outage. A database cannot avoid this without replication.
- Rollback depends on the old image still being on the node or in its
  registry. The agent doesn't prune images yet.

## Alternatives considered

- **Docker's own `HEALTHCHECK`.** It runs the check inside the container,
  which needs a shell and curl or wget in the image. Many images, such as
  distroless and scratch ones, have neither. Probing from outside works for
  any image. A Docker health check defined in the image can be honoured later.
- **Health checks in the control plane.** The control plane is not on the
  path between proxy and app, and must not be needed for a deploy to finish
  safely. The agent is.
- **Moving the network alias instead of dialling container names.** An alias
  can't be moved without disconnecting and reconnecting a container, which
  drops its connections.
- **No automatic rollback; leave the failed spec as desired.** The node would
  keep serving the old version anyway, so the control plane would describe
  something that isn't running. Rolling back keeps them in agreement, and the
  history shows what happened.

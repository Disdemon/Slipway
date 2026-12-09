# ADR-003: Running workloads with the Docker Engine API

- **Status:** Accepted
- **Date:** 2026-12-09

## Context

[ADR-002](0002-agent-enrollment-and-desired-state.md) gives every node a signed
desired state. This record fixes how `slip-agent` turns the workloads in that
document into running containers, and how it reports back.

Requirements:

- Containers keep running, and restart after a crash or reboot, when the agent
  or the control plane is down.
- The agent never touches containers it did not create.
- A change to a workload replaces its container; an unchanged workload is left
  alone, however often the agent reconciles.
- Removing a workload never deletes its data.

## Decision

### Docker Engine API, without the SDK

The agent talks to Docker's HTTP API (version 1.44, Docker 25 and later) over
its Unix socket, or over TCP via `DOCKER_HOST`. It uses a small client of its
own for the eight calls it needs rather than the Docker Go SDK, which pulls in
a large dependency tree and changes module paths between releases.

### Workload spec

A workload in the desired state has a name, an image, an optional command,
environment variables, published ports, named volumes, and memory and CPU
limits. Names are DNS labels, unique per node. Ports must not clash between
workloads on the same node. Only named volumes can be mounted: no host paths,
no privileged mode, no added capabilities.

Until projects and services land (slice 3), operators set workloads on a node
directly: `slip run`, `slip ps`, `slip rm`.

### Ownership and identity

Every container the agent creates carries labels:

| Label | Value |
|-------|-------|
| `slipway.managed` | `true` |
| `slipway.node` | the node ID |
| `slipway.workload` | the workload name |
| `slipway.spec-hash` | SHA-256 of the workload spec |

The agent lists only containers with `slipway.managed=true` and its own node
ID. Everything else on the host is invisible to it.

The spec hash is taken over a fixed JSON encoding of the spec (map keys
sorted), so it does not change when the agent is upgraded. The container is
named `slipway-<workload>-<hash prefix>`.

### Reconcile pass

Every 10 seconds, and straight away when a new desired state arrives:

1. With no desired state yet (a fresh agent), do nothing. An agent that does not
   know what should run never removes anything.
2. For each desired workload:
   - A container with the current spec hash exists: start it if it is stopped,
     and remove containers of older specs.
   - None exists: pull the image if it is not on the node (a reference without
     a tag means `:latest`), create the new container and start it, then remove
     the old ones. If the workload publishes host ports, the old container is
     removed first, since both cannot hold the port. That gap closes with the
     edge proxy and blue/green deploys in slices 4 and 5.
   - A failure is recorded for that workload and the pass moves on to the next.
     The next pass retries.
3. Remove containers whose workload is no longer desired.

Removal stops a container gracefully (10 seconds) and then deletes it. Volumes
are never deleted.

Containers use the `unless-stopped` restart policy, so Docker itself restarts
them after crashes and reboots, without the agent.

### Status

After each pass the agent reports, per workload, its state (starting, running,
stopped or failed), container ID and last error, and the generation it
reconciled. It sends a report only when something changed, plus once per
connection. `slipd` keeps the latest report in memory and shows it in
`slip ps`.

## Consequences

**Good**

- Workloads survive agent and control-plane outages; Docker restarts them.
- Running the agent on a host with other containers is safe.
- Reconciling is idempotent: an unchanged spec never restarts a container.

**Costs**

- Images referenced by tag are pulled only when missing, so a moved `latest`
  tag is not picked up. Builds in slice 5 will deploy by digest.
- Workloads with host ports have a short gap during replacement until slice 4.
- Environment variables, including secrets, are stored in plain text in the
  desired state, slipd's state file and the agent's cache (all readable only by
  their owner). Encrypted secret references replace them later.
- Image pulls from private registries need credentials, which come with the
  built-in registry.
- Anonymous volumes of replaced containers are left behind rather than risk
  deleting data. A cleanup command can come later.

## Alternatives considered

- **Docker Go SDK:** heavy dependencies and churn for a handful of calls.
- **containerd directly:** fewer moving parts on the node, but no Docker Compose
  compatibility for `slip eject`, and users expect `docker ps` to show their
  apps.
- **Docker Compose projects per workload:** an extra layer to drive and parse,
  with less control over replacement order.
- **Restart policy `always`:** would restart containers that an operator
  stopped by hand while debugging.

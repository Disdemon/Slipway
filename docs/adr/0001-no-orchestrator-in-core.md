# ADR-001: No Swarm, no Kubernetes in the core

- **Status:** Accepted
- **Date:** 2026-12-09

## Context

Slipway runs apps across one or more servers. Existing self-hosted platforms
pick one of two paths:

- **Docker Swarm** for multi-node scheduling. Swarm is in maintenance mode and
  its overlay networking, service updates and failure modes are hard to debug.
  When Swarm misbehaves, users have to understand Swarm, not the platform.
- **Plain Docker driven over SSH** from the control plane. Simple, but every
  action needs the panel to be up and able to reach the node, and there is no
  record of what *should* be running, only of what was last pushed.

Kubernetes solves scheduling properly but brings a control plane, etcd, a
networking layer and a learning curve that most of our users (one to a few
dozen servers) do not need and do not want to operate.

We want three properties together:

1. Apps keep running and keep restarting if the control plane is down.
2. Drift is detected and fixed automatically, not only at deploy time.
3. When something breaks, the explanation is in Slipway's own terms (a deploy,
   a desired-state change, a failed health check), not an orchestrator's.

## Decision

The core does not depend on Docker Swarm or Kubernetes. Instead:

- Every node runs **`slip-agent`**, a single Go binary.
- The agent **dials out** to `slipd` over mTLS gRPC. Nodes need no inbound
  management ports.
- `slipd` publishes a **signed desired-state document** per node. The agent
  reconciles the node to it about every 10 seconds, driving the Docker Engine
  API, the Caddy admin API and the WireGuard mesh directly.
- The agent keeps a **local cache** of the last valid desired state, so it keeps
  converging to it during a control-plane outage.
- Placement (which node runs which service) is decided by `slipd` with simple,
  explainable rules: pinned node, labels, then least-loaded. It is written into
  the desired state, so it is visible and auditable.

Kubernetes may come later as an **optional deploy target** (v2), where Slipway
renders manifests for a cluster the user already runs. It will never be
required.

## Consequences

**Good**

- One small binary per node to install, upgrade and reason about.
- Control-plane outages do not take apps down.
- Desired state is data: it can be diffed, audited, rolled back, and explained
  by the AI assistant.
- No Swarm-specific failure modes or networking surprises.

**Costs**

- We own scheduling, restart policy, rolling and blue/green switching, and
  service discovery. These must be well tested (unit tests, the e2e suite and
  chaos tests that kill the control plane and agents mid-deploy).
- No automatic rescheduling onto another node when a node dies in the MVP.
  Failover for stateless services is a v1 feature built on the same desired
  state.
- Users who already run Kubernetes get less out of Slipway until the v2 target
  exists.

## Alternatives considered

- **Docker Swarm:** rejected for its maintenance status and opaque failures.
- **Kubernetes (k3s) bundled in the core:** rejected for operational weight on
  small installs; kept as an optional target instead.
- **Nomad:** capable, but adds a second system to operate and a license we do
  not control.
- **Push over SSH from the control plane:** rejected because apps would depend
  on the panel being reachable, and there would be no continuous drift repair.

# ADR-001: No Swarm, no Kubernetes in the core

- **Status:** Accepted
- **Date:** 2026-12-09

## Context

DokForge runs apps across one or more servers. Existing self-hosted platforms
pick one of two paths:

- **Docker Swarm** for multi-node scheduling. Swarm mode ships with Docker
  Engine and is documented for production use, but it adds an orchestration
  layer of its own: distributed overlay networking and Swarm's service
  semantics (tasks, update configs, placement), which the platform then has
  to expose to its users or hide from them. When a service misbehaves, users
  end up reasoning about Swarm as well as the platform. Swarm also has a
  smaller ecosystem than Kubernetes.
- **Plain Docker driven over SSH** from the control plane. Simple to build,
  but push-based: the control plane has to be available to start a deploy or
  change configuration. Running containers are fine without it (Docker's
  restart policies, such as `unless-stopped`, restart them), but with no
  agent on the node there is no continuous reconciliation loop to notice
  drift and correct it, and no record on the node of what *should* be
  running, only of what was last pushed.

Kubernetes solves scheduling properly but brings a control plane, etcd, a
networking layer and a learning curve that most of our users (one to a few
dozen servers) do not need and do not want to operate.

We want three properties together:

1. Apps keep running, and keep converging to their desired state, if the
   control plane is down.
2. Drift is detected and fixed automatically, not only at deploy time.
3. When something breaks, the explanation is in DokForge's own terms (a deploy,
   a desired-state change, a failed health check), not an orchestrator's.

## Decision

The core does not depend on Docker Swarm or Kubernetes. Instead:

- Every node runs **`dok-agent`**, a single Go binary.
- The agent **dials out** to `dokd` over mTLS gRPC. Nodes need no inbound
  management ports.
- `dokd` publishes a **signed desired-state document** per node. The agent
  reconciles the node to it about every 10 seconds, driving the Docker Engine
  API, the Caddy admin API and the WireGuard mesh directly.
- The agent keeps a **local cache** of the last valid desired state, so it keeps
  converging to it during a control-plane outage.
- Placement (which node runs which service) is decided by `dokd` with simple,
  explainable rules: pinned node, labels, then least-loaded. It is written into
  the desired state, so it is visible and auditable.

Kubernetes may come later as an **optional deploy target** (v2), where DokForge
renders manifests for a cluster the user already runs. It will never be
required.

## Consequences

**Good**

- One small binary per node to install, upgrade and reason about.
- Control-plane outages do not take apps down.
- Desired state is data: it can be diffed, audited, rolled back, and explained
  by the AI assistant.
- Scheduling, deployment, networking and reconciliation are DokForge's own
  code, so their behaviour is DokForge's to choose, test and explain, rather
  than part of another orchestrator's operational model.

**Costs**

- We own scheduling, restart policy, rolling and blue/green switching, and
  service discovery. These must be well tested (unit tests, the e2e suite and
  chaos tests that kill the control plane and agents mid-deploy).
- No automatic rescheduling onto another node when a node dies in the MVP.
  Failover for stateless services is a v1 feature built on the same desired
  state.
- Users who already run Kubernetes get less out of DokForge until the v2 target
  exists.

## Alternatives considered

- **Docker Swarm:** it provides multi-node scheduling, but adds another
  orchestration layer, distributed networking and service-management
  semantics that DokForge would need to expose or abstract. We want direct
  control over scheduling, deployment, networking and reconciliation rather
  than making Swarm's behaviour part of DokForge's operational model.
- **Kubernetes (k3s) bundled in the core:** rejected for operational weight on
  small installs; kept as an optional target instead.
- **Nomad:** capable, but adds a second system to operate and a license we do
  not control.
- **Push over SSH from the control plane:** simple, but deploys and changes
  need the control plane available to start them, and without a persistent
  agent on the node there is no continuous reconciliation loop to detect and
  correct drift.

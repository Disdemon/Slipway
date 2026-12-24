---
title: Architecture
description: The pieces of Slipway, what each one does, and what happens when one fails.
sidebar: { order: 2 }
---
## The pieces

| Piece | Runs on | What it does |
|---|---|---|
| `slipd` | One server | The control plane: API, dashboard, job queue, scheduler. Keeps its state in Postgres 15 or later. |
| `slip-agent` | Every server | Dials out to slipd, receives the signed desired state, and makes the server match it: containers, the Caddy edge proxy, the WireGuard mesh, builds, backups. |
| `slip` | Your computer, CI | The CLI. It uses the same API as the dashboard. |
| The Control Center | Your browser | The dashboard, served by slipd. |

## Agents, not an orchestrator

Slipway has no Kubernetes or Swarm underneath. Each agent reconciles its own server to the state slipd last signed, with Docker. So:

- **Apps keep running if slipd is down.** Containers keep running and restarting, and the edge proxy keeps serving.
- **Agents dial out.** Servers need no inbound port for the control plane; agents connect to slipd's agent port (7443) and keep the connection open.
- **Desired state is signed.** An agent only acts on state slipd signed.

Every pull request to Slipway runs a chaos test in CI: it kills slipd during a deploy, cuts slipd off from the agent while a change is made, and fills the disk, while two apps are probed several times a second. Not one probe may fail, and everything must come back on its own.

## Networking

- Each server runs **Caddy** on ports 80 and 443 as its edge proxy, with automatic HTTPS for every domain.
- Servers join a **WireGuard mesh** on UDP 51820. Services reach each other by name, such as `db.shop.internal`, and each project's environment sees only its own services.
- Builders keep the images they build in a **private registry** on the mesh, so a service built on one server runs on any.

## Data

- slipd's state is in Postgres. Every secret in it is encrypted with a key per project, wrapped by the master key in `/etc/slipway/master.key`. See [Security](/operations/security/).
- Database and volume backups go straight from the server to your S3 bucket, through links slipd signs for each file, so the bucket's keys stay with slipd. Volume backups are restic repositories, encrypted; restic on the server runs with no network and reaches its repository through the agent.

## In the repository

| Path | What it is |
|---|---|
| `cmd/slipd`, `cmd/slip-agent`, `cmd/slip` | The three programs |
| `internal/` | Shared packages: `api`, `state`, `reconcile`, `build`, `proxy`, `mesh`, `data`, `observe`, `ai`, `auth` |
| `proto/`, `gen/` | The agent protocol (gRPC) and its generated code |
| `web/` | The Control Center (React, TypeScript, Vite, Tailwind) |
| `templates/`, `catalogue/` | App templates, and the community catalogue |
| `deploy/` | The installer and its tests |
| `site/` | This website |
| `docs/adr/` | [The architecture decisions](/adr/) |

## Learn more

- [ADR-001: No orchestrator in the core](/adr/0001-no-orchestrator-in-core/)
- [ADR-002: Agent enrollment and desired state](/adr/0002-agent-enrollment-and-desired-state/)
- [ADR-005: Edge proxy and TLS](/adr/0005-edge-proxy-and-tls/)

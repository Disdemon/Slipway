# Slipway

A self-hosted platform for deploying apps, databases and services on your own
servers, with an AI infrastructure assistant that works under permission
controls you set.

> **Status: pre-alpha.** Nothing here is usable yet. Follow along or help shape it.

## What makes it different

- **Agents, not an orchestrator.** Each server runs `slip-agent`, which dials out
  to the control plane and reconciles the node to a signed desired state. Apps
  keep running if the panel goes down. See [ADR-001](docs/adr/0001-no-orchestrator-in-core.md).
- **Safe deploys by default.** Health-gated blue/green deploys with automatic
  rollback, and preview environments with masked database clones.
- **Backups you have tested.** Scheduled restore drills and point-in-time
  recovery for Postgres.
- **Config as code, with an exit.** One `slipway.toml` per project, two-way
  GitOps sync, and `slip eject` to plain Docker Compose plus a Caddyfile.
- **An assistant you can trust with production.** Typed tools in risk tiers,
  a policy engine, plan → approve → act → verify, a full audit log and undo.

## Components

| Path | What it is |
|------|------------|
| `cmd/slipd` | Control plane: API, state (Postgres), job queue |
| `cmd/slip-agent` | Node agent: reconciles containers, edge proxy and mesh |
| `cmd/slip` | CLI |
| `internal/` | Shared packages (`api`, `state`, `reconcile`, `build`, `proxy`, `mesh`, `data`, `observe`, `ai`, `auth`) |
| `web/` | Control Center dashboard (React, TypeScript, Vite, Tailwind) |
| `templates/` | One-click app templates |
| `deploy/` | Install scripts and dev environment |
| `docs/` | Documentation and [architecture decisions](docs/adr/) |
| `test/e2e/` | End-to-end tests |

## Development

Requirements: Go 1.25+, Node 24+, pnpm, Docker.

```sh
make dev-db          # local Postgres
go run ./cmd/slipd   # API on :7070
cd web && pnpm install && pnpm dev   # dashboard on :5173, proxies /api to slipd
```

Run the checks CI runs:

```sh
go vet ./... && go test ./...
cd web && pnpm build
```

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md).

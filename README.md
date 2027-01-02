<p align="center"><img src="site/public/favicon.svg" width="88" height="88" alt="" /></p>

<h1 align="center">DokForge</h1>

**Push to deploy, on servers you own.** DokForge is a self-hosted platform for
apps, databases and preview environments: push to git and it builds, deploys
and serves your app over HTTPS on any Linux server you rent, with an AI
assistant that works under permission controls you set.

[![CI](https://github.com/Disdemon/DokForge/actions/workflows/ci.yml/badge.svg)](https://github.com/Disdemon/DokForge/actions/workflows/ci.yml)
[![License: Apache-2.0](https://img.shields.io/badge/license-Apache--2.0-3f3f46)](LICENSE)
[![Docs](https://img.shields.io/badge/docs-disdemon.github.io%2FDokForge-3f3f46)](https://disdemon.github.io/DokForge/)

> **Status: pre-alpha.** Everything below is built and tested in CI, and the
> [first releases](https://github.com/Disdemon/DokForge/releases) are out. Expect
> rough edges: try it on a spare server, and tell us what breaks.

**Try it:** the [live demo](https://disdemon.github.io/DokForge/demo/) is the real
dashboard on made-up apps, in your browser. Nothing to install.

**Docs:** [disdemon.github.io/DokForge](https://disdemon.github.io/DokForge/):
install, guides, the CLI reference and the [architecture decisions](docs/adr/).

## What makes it different

- **Agents, not an orchestrator.** Each server runs `dok-agent`, which dials
  out to the control plane and reconciles the node to a signed desired state.
  Apps keep running, and keep converging, if the control plane is down. See
  [ADR-001](docs/adr/0001-no-orchestrator-in-core.md).
- **Safe deploys by default.** Health-gated blue/green deploys with automatic
  rollback, and a preview environment for every pull request, or any branch or image.
- **Data that survives.** Scheduled restore drills, point-in-time recovery for
  Postgres, and a second copy on another server that takes over by itself.
- **Config as code, with an exit.** One `dokforge.toml` per project, applied on
  push, and `dok eject` to plain Docker Compose plus a Caddyfile.
- **An assistant you can trust with production.** Typed tools in risk tiers,
  policies, plan → approve → act → verify, a full audit log and undo.

## What's in it

| | |
|---|---|
| **Deploy** | Git push, Dockerfile, Railpack or an image; Docker Compose; 20 one-click templates and community catalogues; replicas across servers |
| **Environments** | Projects with production, staging and per-PR previews; variables, secrets and references, also from Infisical; custom domains with automatic HTTPS |
| **Data** | Postgres, MySQL, MariaDB, MongoDB and Redis; S3 backups, restore drills, point-in-time recovery and a second copy that takes over for Postgres; volume backups |
| **Operate** | Live and stored logs with search and drains, HTTP request logs, traffic and response times for each app, metrics, alerts (chat, email, phone, PagerDuty, webhooks) with thresholds per project, uptime checks and status pages, cron jobs, a shell into any container |
| **Servers** | WireGuard mesh between servers, a registry on each builder, image cleanup, system updates; create servers on Hetzner or DigitalOcean, DNS on Cloudflare |
| **Teams** | Roles and project limits, SSO (Google, GitHub, OIDC), passkeys, two-factor sign-in, an audit log with a hash chain, image scanning for known holes |
| **AI** | Diagnosis from logs and metrics, reversible actions with approvals, and an MCP server for your own AI tools |

## Install

On a fresh Ubuntu 22.04, 24.04 or 26.04 or Debian 12 or 13 server, with a DNS name pointing at it
(we try each change to the installer on all of them):

```sh
curl -fsSL https://github.com/Disdemon/DokForge/releases/latest/download/install.sh | sudo sh -s -- --domain dok.example.com --email you@example.com
```

It installs Docker if needed and DokForge under systemd, then prints a setup
code for the dashboard at `https://dok.example.com`. It installs only releases
signed by this repository's release workflow: see
[Verifying releases](https://disdemon.github.io/DokForge/operations/verifying-releases/). The
[install guide](https://disdemon.github.io/DokForge/start/install/) covers
adding servers, the mesh's firewall port, and backing up the master key.

## Components

| Path | What it is |
|------|------------|
| `cmd/dokd` | Control plane: API, state (Postgres), job queue |
| `cmd/dok-agent` | Node agent: reconciles containers, edge proxy and mesh |
| `cmd/dok` | CLI |
| `internal/` | Shared packages (`api`, `state`, `reconcile`, `build`, `proxy`, `mesh`, `data`, `observe`, `ai`, `auth`) |
| `proto/`, `gen/` | Agent protocol (gRPC) and its generated Go code |
| `tools/` | Pinned code-generation tools, run with `go tool -modfile=tools/go.mod` |
| `web/` | Control Center dashboard (React, TypeScript, Vite, Tailwind) |
| `templates/` | One-click app templates |
| `catalogue/` | Community template catalogue, and the Coolify importer |
| `deploy/` | Install scripts and dev environment |
| `docs/` | Documentation and [architecture decisions](docs/adr/) |
| `site/` | The website: landing page and docs ([ADR-046](docs/adr/0046-website.md)); `make site` builds it |
| `test/e2e/` | End-to-end tests |

## Development

Requirements: Go 1.26+, Node 24+, pnpm, and Docker on the nodes.

```sh
make web                                                     # build the dashboard that dokd embeds
go run ./cmd/dokd --dev-postgres --data-dir ./.dev/dokd    # API and dashboard on 127.0.0.1:7070
go run ./cmd/dok login
go run ./cmd/dok token create                               # prints a join command for a node
make test
```

The [development guide](https://disdemon.github.io/DokForge/reference/development/)
walks through joining this machine as a node, deploying, and the test suites.

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md). Bugs and ideas go in
[issues](https://github.com/Disdemon/DokForge/issues/new/choose).

## Security

Report a vulnerability privately: see the [security policy](SECURITY.md).

## License

[Apache License 2.0](LICENSE). The DokForge name and logo are not covered by the
license: see [TRADEMARKS.md](TRADEMARKS.md).

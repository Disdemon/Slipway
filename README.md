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
| `proto/`, `gen/` | Agent protocol (gRPC) and its generated Go code |
| `tools/` | Pinned code-generation tools, run with `go tool -modfile=tools/go.mod` |
| `web/` | Control Center dashboard (React, TypeScript, Vite, Tailwind) |
| `templates/` | One-click app templates |
| `deploy/` | Install scripts and dev environment |
| `docs/` | Documentation and [architecture decisions](docs/adr/) |
| `test/e2e/` | End-to-end tests |

## Development

Requirements: Go 1.26+, Node 24+, pnpm, and Docker on the nodes.

Run a control plane and join this machine to it as a node:

```sh
make web                                       # build the dashboard that slipd embeds
go run ./cmd/slipd --dev-postgres --data-dir ./.dev/slipd   # API and dashboard on 127.0.0.1:7070, agents on :7443
# open http://127.0.0.1:7070 and make the owner account with the setup code slipd logs
go run ./cmd/slip login                        # signs the CLI in; the token goes in your config folder
go run ./cmd/slip token create                 # prints a join command
go run ./cmd/slip-agent join --server localhost:7443 --token <token> --data-dir ./.dev/agent
go run ./cmd/slip-agent run --data-dir ./.dev/agent
go run ./cmd/slip nodes                        # the node shows as connected
go run ./cmd/slip run --name web --image nginx:1.27 -p 8080:80
go run ./cmd/slip ps                           # running, once the image is pulled
go run ./cmd/slip projects create shop         # services live in projects ("default" otherwise)
go run ./cmd/slip run --name app --image nginx:1.27 --domain app.localhost
curl -k https://app.localhost/                 # through the node's Caddy edge proxy
go run ./cmd/slip run --name app --image nginx:1.28 --domain app.localhost   # waits for the health check
go run ./cmd/slip deploys app                  # deploy history
go run ./cmd/slip rollback app                 # back to the previous deploy that succeeded
go run ./cmd/slip nodes builder <node-id>      # let this node build images from git
go run ./cmd/slip run --name site --git https://github.com/you/site --domain site.localhost
go run ./cmd/slip deploy site                  # build the branch head again and deploy it
go run ./cmd/slip builds site                  # build history; --log N for one build's log
go run ./cmd/slip env set app LOG_LEVEL=debug  # change env vars, as a health-checked deploy
go run ./cmd/slip ps --watch                   # live status, updated as things change
```

The Control Center at http://127.0.0.1:7070 shows every server, project,
service and domain with live status. A service's page says why it is
unhealthy, and has its deploy and build history, build logs, its environment
variables, and buttons to redeploy, build and roll back. Press Ctrl+K (⌘K) to
jump to anything. Instead of the setup code, `slipd admin create --email
you@example.com` makes the account from the server's shell, and `slipd admin
password` resets a password. For CI, make an API token in Settings or with
`slip tokens create ci`, and pass it as `SLIP_TOKEN`. slipd serves plain HTTP
on 127.0.0.1 by default: to reach it from elsewhere, put it behind an HTTPS
proxy, or pass `--tls-cert` and `--tls-key`. See
[ADR-008](docs/adr/0008-control-center-auth-and-events.md).

Every change to a service is a deploy. The new container takes traffic only
once it passes its health check (`--health-path`, `--health-port`,
`--health-timeout`, or a sensible default). If it fails, the previous version
keeps serving and the service rolls back to it. See
[ADR-006](docs/adr/0006-health-gated-deploys-and-rollback.md).

A service can come from a git repository instead of an image: Slipway builds
its Dockerfile with BuildKit on a node marked as a builder (capped at
`--cpus` and `--memory`, half the node by default), and deploys each build
like any other change. `slip webhook site` prints a webhook for the repository
so every push to the branch builds and deploys; serve it with
`slipd --hooks-addr :8080 --public-url https://slip.example.com` behind HTTPS.
A token (`--git-token-stdin`) reaches private repositories and marks GitHub
commits with each build's status. See [ADR-007](docs/adr/0007-builds-from-git.md).

With previews on, each pull request into a git service's branch gets its own
copy of the project, built from the pull request and served at
`<service>-<project>-pr<N>.<domain>`:

```sh
slip previews enable --project shop --domain preview.example.com   # then point *.preview.example.com at your servers
slip previews env set --project shop DATABASE_URL=postgres://staging...
slip previews                                                      # list them; slip previews rm shop-pr12 removes one
```

The webhook must also send pull request events. A preview is updated on each
push, removed when its pull request closes or after `--ttl` (72h) without a
push, and capped at `--max` (5) per project; with a token, Slipway keeps one
comment on the pull request with its links. Previews start with empty volumes
and run with the project's environment variables, references to its services
pointed at their preview copies. **Anything else, such as an external
`DATABASE_URL` or a payment key, still reaches production** unless you
override it with `slip previews env set`. Pull requests from forks get no
preview. See [ADR-009](docs/adr/0009-preview-environments.md).

Each node runs Caddy as its edge proxy on ports 80 and 443 (so services cannot
publish those), with automatic HTTPS for every `--domain`. Point a domain's DNS
at the node that runs the service; `slip ps` shows which one. Pass
`slipd --acme-email you@example.com` so the certificate authority can reach
you. Names under `.localhost` get certificates from Caddy's own CA.

slipd keeps its state in Postgres 15 or later. `--dev-postgres` runs a private
one inside the data directory (downloaded on first use); to use your own, pass
`--database-url postgres://...` instead; `make dev-db` starts one at
`postgres://slipway:slipway@127.0.0.1:5432/slipway?sslmode=disable`. slipd applies database migrations when it starts;
`slipd migrate status|up|down [n]` manages them by hand.

`go test ./...` starts its own throwaway Postgres too, so it needs no setup. Set
`SLIPWAY_TEST_DATABASE_URL` to run the tests against a server of your own
instead; each test creates and drops its own database there.

The agent needs Docker 25 or later on the node (it uses the Unix socket, or
`DOCKER_HOST=tcp://...`). Set `SLIPWAY_DOCKER_TESTS=1` to also run the tests
that drive a real Docker daemon; with `SLIPWAY_BUILD_TEST_REPO` (this
repository's https URL) and `SLIPWAY_BUILD_TEST_COMMIT` (a pushed commit) they
also build with a real BuildKit.

To work on the dashboard, `cd web && pnpm install && pnpm dev` serves it on
port 5173 with live reload, proxying `/api` to slipd. `make web` builds it into
`internal/webui/dist`, which slipd embeds; a slipd built without it serves a
page saying to run `make web`.

The agent protocol is defined in [`proto/`](proto/slipway/agent/v1/agent.proto). After changing it,
run `make proto` and commit the regenerated code in `gen/`.

Run the checks CI runs:

```sh
gofmt -l . && go vet ./... && go test ./...
go tool -modfile=tools/go.mod buf lint
cd web && pnpm build
```

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md).

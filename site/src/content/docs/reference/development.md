---
title: Development
description: Run Slipway from source, run its tests, and work on the dashboard and this site.
sidebar: { order: 3 }
---
Requirements: Go 1.27.3+, Node 24+, pnpm, and Docker on the servers that run apps.

## Run it from source

```sh
make web                                            # build the dashboard that slipd embeds
go run ./cmd/slipd --dev-postgres --data-dir ./.dev/slipd   # API and dashboard on 127.0.0.1:7070, agents on :7443
# open http://127.0.0.1:7070 and make the owner account with the setup code slipd logs
go run ./cmd/slip login
go run ./cmd/slip token create                      # prints a join command
go run ./cmd/slip-agent join --server localhost:7443 --token <token> --data-dir ./.dev/agent
go run ./cmd/slip-agent run --data-dir ./.dev/agent
go run ./cmd/slip run --name app --image nginx:1.27 --domain app.localhost
curl -k https://app.localhost/                      # through the node's Caddy edge proxy
```

`--dev-postgres` runs a private Postgres inside the data directory. To use your own, pass `--database-url postgres://...`; `make dev-db` starts one. slipd applies its migrations when it starts; `slipd migrate status|up|down [n]` manages them by hand.

## Tests

```sh
gofmt -l . && go vet ./... && go test ./...
go tool -modfile=tools/go.mod buf lint
cd web && pnpm build
```

- `go test ./...` starts its own throwaway Postgres. Set `SLIPWAY_TEST_DATABASE_URL` to use a server of your own.
- `SLIPWAY_DOCKER_TESTS=1` also runs the tests that drive a real Docker daemon; with `SLIPWAY_BUILD_TEST_REPO` and `SLIPWAY_BUILD_TEST_COMMIT` they build with a real BuildKit.
- CI also installs Slipway on a fresh runner, upgrades the newest release to your code (`deploy/test-upgrade.sh`), and runs the [chaos tests](/reference/architecture/#agents-not-an-orchestrator).

## The dashboard

`cd web && pnpm install && pnpm dev` serves it on port 5173 with live reload, proxying `/api` to slipd. `make web` builds it into `internal/webui/dist`.

## The agent protocol

It is defined in `proto/`. After changing it, run `make proto` and commit the regenerated code in `gen/`.

## This website

```sh
cd site && pnpm install && pnpm dev                 # the landing page and docs, with live reload
make site-cli                                       # after changing slip's help text
```

The docs are Markdown in `site/src/content/docs/`. The decisions under `/adr/` are copied from `docs/adr/` at build time, so edit them there. The [CLI reference](/reference/cli/) is generated from `slip`'s own help text, and the [API reference](/api/) from the API's source: after changing a route or what it takes, run `go run ./internal/api/apidoc/cmd/build-openapi`. A new route needs a line in `internal/api/apidoc/routes.go`.

## The live demo

The [live demo](/demo/) is the dashboard in `web/`, built with made-up answers in place of slipd's ([why](/adr/0093-live-demo/)).

```sh
cd web && pnpm install && pnpm demo                 # build it into site/public/demo
cd ../site && pnpm install && pnpm pictures         # photograph it for the landing page
pnpm build && pnpm check                            # build the site, then open every screen of the demo
```

The answers are in `web/src/demo/`, one for each call in `web/src/api.ts`, with the same types. When a screen makes a new call, answer it in `web/src/demo/api.ts`: the check fails when a screen gets no answer, prints an error or asks for anything outside the demo.

See [CONTRIBUTING.md](https://github.com/Disdemon/Slipway/blob/main/CONTRIBUTING.md).

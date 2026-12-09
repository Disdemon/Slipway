# Contributing to Slipway

## Commits

We use [Conventional Commits](https://www.conventionalcommits.org/), which
drive the changelog and release versions:

```
feat(agent): reconcile container restart policy
fix(api): return 404 for unknown projects
docs(adr): record the registry decision
```

Common types: `feat`, `fix`, `docs`, `refactor`, `test`, `build`, `ci`, `chore`.
Scopes match the component: `slipd`, `agent`, `cli`, `web`, `api`, `state`,
`build`, `proxy`, `mesh`, `data`, `observe`, `ai`, `auth`.

## Pull requests

- Branch from `main`; keep a PR to one change.
- CI must pass: `gofmt`, `go vet`, `go test -race`, and the web build.
- Decisions that change the architecture need an ADR in `docs/adr/`.

## Architecture decisions

Read the [ADR index](docs/adr/README.md) before proposing large changes.

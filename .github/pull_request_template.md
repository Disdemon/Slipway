## What and why

<!-- What this changes, and the problem it solves. Link the issue or ADR. -->

## How it was tested

<!-- Tests added or run, and anything checked by hand (dashboard, CLI, a real server). -->

## Checklist

- [ ] `make test` passes, and `gofmt` / `go vet` are clean
- [ ] New behaviour has tests; the chaos test still passes if the agent or edge proxy changed
- [ ] Docs updated: the guide in `site/src/content/docs/`, an ADR for a new decision, and `make site-cli` if `slip`'s help changed
- [ ] No secrets, tokens or real customer data in code, tests or logs

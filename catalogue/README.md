# Community templates

Slipway's community catalogue. Unlike the verified templates in
[`templates/`](../templates), which are built into slipd and
deploy-tested in CI, these have not been tested by Slipway, and the
dashboard says so before it deploys one. slipd fetches
[`index.json`](index.json) from this repository every hour. See
[ADR-038](../docs/adr/0038-community-templates.md).

Each folder holds a `template.toml` and a `slipway.toml`, in the same
format as a verified template.

- **Add or change one:** edit its folder, then run
  `go run ./catalogue/cmd/build-index` to rebuild `index.json`.
  `go test ./catalogue` checks that every template loads and that the
  index is up to date.
- **Promote one to verified:** move it to `templates/`, give it a `[check]`
  that proves it works, and let the template deploy test pass.
- **Import Coolify's templates again:** check out
  [coollabsio/coolify](https://github.com/coollabsio/coolify), then run
  `go run ./catalogue/cmd/import-coolify -from <checkout>/templates/compose`.
  `import-report.md` lists what was left out, and why.

## Licence

Most of these templates are converted from
[Coolify's templates](https://github.com/coollabsio/coolify/tree/main/templates/compose)
by `catalogue/cmd/import-coolify`. They are changed from the originals:
- Coolify's variables become Slipway inputs, generated secrets and
  references.
- Databases become ones Slipway manages.
- Services and volumes are renamed after the app.

Each converted template says where it came from. Coolify's templates are
licensed under the Apache License 2.0, copyright Andras Bacsai: see
[LICENSE-coolify](LICENSE-coolify).

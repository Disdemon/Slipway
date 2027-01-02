# Community templates

DokForge's community catalogue. Unlike the verified templates in
[`templates/`](../templates), which are built into dokd and
deploy-tested in CI, these have not been tested by DokForge, and the
dashboard says so before it deploys one. dokd fetches
[`index.json`](index.json) from this repository every hour. See
[ADR-038](../docs/adr/0038-community-templates.md).

Each folder holds a `template.toml` and a `dokforge.toml`, in the same
format as a verified template, and a `logo.svg` or `logo.png` of at most
24 KiB if there is one.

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
- **Import Dokploy's templates again:** check out
  [Dokploy/templates](https://github.com/Dokploy/templates), then run
  `go run ./catalogue/cmd/import-dokploy -from <checkout>/blueprints`.
  `import-report-dokploy.md` lists what was left out. Images with a tag that
  moves, such as `latest`, are pinned to the digest in `digests.json`: delete
  one there to take the newest.
- **Mend an imported one:** an import would undo a change to its folder, so
  put what its Compose file leaves out or gets wrong in
  `internal/convert/fixes.yaml`, which is laid over that file like a Compose
  override file.
- **Newer versions** come every week: the workflow *Catalogue updates* opens a pull
  request with the apps that started with them. `versions.json` has what they
  moved to, so that an import keeps it. By hand:
  `go run ./catalogue/cmd/update-images -look plan.json`, then the same with
  `-apply plan.json`. See
  [ADR-123](../docs/adr/0123-templates-between-releases.md).
- **After both imports,** run the Coolify import once more, which takes logos from the
  apps both have, then `build-index`.

## Licence

Most of these templates are converted from
[Coolify's templates](https://github.com/coollabsio/coolify/tree/main/templates/compose)
by `catalogue/cmd/import-coolify`. They are changed from the originals:
- Coolify's variables become DokForge inputs, generated secrets and
  references.
- Databases become ones DokForge manages.
- Services and volumes are renamed after the app.

The others are converted from
[Dokploy's templates](https://github.com/Dokploy/templates) by
`catalogue/cmd/import-dokploy`, and changed in the same ways.

Each converted template says where it came from.
- Coolify's templates are licensed under the Apache License 2.0, copyright
  Andras Bacsai: see [LICENSE-coolify](LICENSE-coolify).
- Dokploy's templates are licensed under the MIT License, copyright Dokploy and
  Carlos Ortiz: see [LICENSE-dokploy](LICENSE-dokploy).

Logos and names belong to the projects they stand for. They are here only to
say which app a template runs, and mean no endorsement. Ask in an issue to have
one taken out.

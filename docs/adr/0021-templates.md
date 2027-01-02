# ADR-021: Maintained templates

**Status:** Accepted, extended by [ADR-123](0123-templates-between-releases.md)

## Context

Coolify and CapRover win people over with big one-click catalogues, and
lose them when the templates rot: pinned to images nobody updates, or
broken by an app's new major version with no one noticing. The spec asks for
"fewer things, maintained": 20 templates for the MVP, each with a CI deploy
test, kept current by automated update pull requests.
[ADR-020](0020-dokforge-toml.md) gives us the format: a template is a
dokforge.toml.

## Decision

**Built in, in this repository.** Each template is a folder under
`templates/`: its `dokforge.toml`, and a `template.toml` with its title,
description, category, inputs, the secrets it generates, notes for after
the deploy, and a check for its test. They are embedded in `dokd`, so a
release ships exactly the templates its CI tested, and deploying one needs
no network but the image pulls. There are no third-party catalogues yet.

**The first 20:** Plausible, Umami, Ghost, WordPress, n8n, Uptime Kuma,
Gitea, Vaultwarden, RustFS, Metabase, Grafana, Nextcloud, Directus,
listmonk, NocoDB, Meilisearch, PocketBase, Excalidraw, Mattermost and
Paperless-ngx. RustFS stands in for MinIO, which no longer publishes
Docker images. Databases are DokForge's own (Postgres, MySQL, Redis), so
they are backed up daily; the rest (ClickHouse for Plausible) are services.

**Deploying one is a stack.** `POST /api/v1/projects/{project}/templates/{name}`
renders the file with the inputs (every template has `domain`; others are
domains, emails or text, checked by kind and kept out of TOML syntax), and
applies it as a dokforge.toml stack named after the template. Secrets it
generates (`hex:N`, `base64:N`, `alnum:N`, and
those of [ADR-080](0080-container-settings.md)) are set as each service is made,
and are never in the stack's file; applying the stack again keeps them.
Those a person needs, such as an admin password, are returned once in the
response, since DokForge never shows a secret again. A template is deployed
once per environment, because its services have fixed names; a second copy
goes in another environment or project.

**Patient first deploys.** An app often starts before the database made
with it takes connections, exits, and is restarted by Docker. A rollout
used to fail at the first exit. Now a service's first deploy, with no old
container to fall back to, waits out restarts until its health timeout,
and passes once it runs, and answers, after its last restart. Updates still
fail at the first exit, keeping the old container serving.

**Databases first.** A node rolls out one workload at a time, in name
order, so `umami` went before `umami-db` and spent its whole health timeout
waiting for a database that was not yet started. Now a workload whose
private name (`umami-db.shop.internal`) is in another's environment is
rolled out before it.

**A volume per database.** Volumes are shared by name within an
environment, and every database's was called `data`, so a second database
in an environment (Nextcloud's Redis beside its Postgres) wrote into the
first one's. A new database's volume is now named after it
(`nextcloud-db-data`); one made before keeps `data`, where its data is.
Template volumes are named after their service too, which
`go test ./templates` checks, so two apps in one environment never share
one.

**Tested by deploying them.** `go test ./templates` renders every template
and requires a dokforge.toml with no warnings, pinned images (a version, or
a digest for an image that publishes only `latest`), and a generated value
for every secret it names. The Templates workflow installs DokForge on a
fresh runner per template, deploys it, waits for its services to run, and
fetches its `[check]` at its domain through the edge proxy: on a pull
request, the templates it changes; every Monday, all of them, opening an
issue when one fails.

**Kept current by Renovate.** `renovate.json` finds each `image = "..."` in
the templates and opens a pull request for a new version (or digest),
which the workflow deploys before it is merged. A test checks Renovate's
pattern finds every image the templates run. It also watches what the agent
runs itself (ADR-088). The Renovate GitHub app has
to be installed on the repository.

**Where.** `GET /api/v1/templates`, `GET /api/v1/templates/{name}` and the
deploy above; `dok templates`, `dok templates show <name>` and
`dok templates deploy --domain D [--set KEY=VALUE] <name>`; **Create →
Template** in the dashboard, a searchable gallery with a form for its
inputs.

## Consequences

- Twenty templates cost twenty deploy tests a week, a few runner-hours,
  and someone to merge Renovate's pull requests and fix what breaks.
- An app's breaking major version shows up as a failed pull request, not
  as a broken deploy for a user.
- The gallery uses monograms, not logos, so it ships no trademarks.
- One copy of a template per environment, for now.

## Alternatives considered

- **A separate catalogue repository fetched at runtime.** Updates without a
  release, but what a server deploys would no longer be what was tested
  with its version, and it needs the network. ADR-038 adds this for
  untested *community* templates, beside these verified ones.
- **Deploy all 20 on every pull request.** The strongest guarantee, but a
  long, image-heavy job on every change; changed templates plus a weekly
  run catch the same breakage a little later.
- **Our own update bot.** No third-party app, but more code to own than a
  Renovate pattern.

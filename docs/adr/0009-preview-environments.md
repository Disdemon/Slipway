# ADR-009: Preview environments

- **Status:** Accepted
- **Date:** 2026-12-09

## Context

The spec's v1 Deployment Engine adds a preview environment per pull request:
its own URL, a masked copy of the database, a comment on the pull request with
the link, and removal when the pull request closes or after a time to live.

Slices 1 to 6 gave Slipway everything a preview is made of: projects, services
built from git with per-service GitHub webhooks (ADR-007), health-gated
deploys (ADR-006), domains with automatic HTTPS (ADR-005) and live status
(ADR-008). Slipway does not manage databases yet, so there is nothing to make
a masked copy of. The choices made with the user:

- **A preview copies the whole project.** Real apps need their web, API and
  worker together. Services built from the pull request's repository build at
  its head; the others run as they do in production.
- **Production's environment variables, with preview overrides.** A preview
  copies each service's variables and then applies overrides set for the
  project's previews, such as a `DATABASE_URL` for a staging database. Volumes
  start empty. Masked database copies come once Slipway manages databases.
- **Open core for now.** The spec puts previews in the paid Team tier; the
  license split is a separate, deliberate step before launch.

## Decision

### A preview is a project

A preview is an ordinary project with a link to the project it previews (its
*parent*) and the pull request it is for. Its services are ordinary services,
so everything that works for a service works for a preview's: placement,
builds, health-gated deploys and rollback, domains, the service page, the
palette, `slip ps`, live events. Nothing in the deploy path knows about
previews.

The preview of pull request 12 of project `shop` is the project `shop-pr12`
(the parent's name is cut short to keep it within 30 characters; if the name
is taken, `-2`, `-3` and so on are added). People cannot create projects whose
names end in `-pr<number>` or `-pr<number>-<number>`, so the names stay free
for previews. A parent cannot be deleted while it has previews, and a preview
cannot have previews of its own.

### Turning previews on

Previews are off until turned on per project:

```sh
slip previews enable --project shop --domain preview.example.com [--ttl 72h] [--max 5]
slip previews env set --project shop DATABASE_URL=postgres://staging...
```

- `--domain` is the base for preview URLs. Point a wildcard DNS record
  (`*.preview.example.com`) at the servers. Each preview host gets its own
  certificate through Caddy, as any domain does.
- `--ttl` (default 72 hours, 1 hour to 30 days) is how long a preview lives
  after the last push to its pull request.
- `--max` (default 5, at most 50) caps how many previews the project has at
  once, so a busy repository cannot fill the servers.
- The preview overrides apply to every service of every preview.

`slip previews disable` removes all of the project's previews and turns them
off.

### What starts and stops a preview

The GitHub webhook a service already has (ADR-007) now also takes
`pull_request` events; `slip webhook` lists both events. For a delivery to a
service in a project with previews on:

- `opened`, `reopened` and `synchronize` create the preview or bring it up to
  date with the pull request's new head commit.
- `closed`, merged or not, removes the preview.

A pull request is previewed only when:

- its base branch is the branch the service builds, so a preview shows what
  merging would deploy;
- its head is in the same repository. **Pull requests from forks are never
  previewed**: a preview runs the pull request's code with production's
  environment variables, which would hand them to anyone who can open a pull
  request. This is the same line GitHub Actions draws around secrets.

Two services built from the same repository each get the delivery. Updating a
preview is idempotent, so the second delivery changes nothing.

### What a preview contains

Each time a preview is created or updated, Slipway copies every service of
the parent as it is at that moment:

- **Services built from the pull request's repository** get the pull
  request's branch as their source and build its head commit. Until the first
  build succeeds they have no image and do not run.
- **Every other service** runs the parent's current image. A service built
  from another repository is copied as an image, so it does not build.
- **Domains:** a service with a domain gets one preview host,
  `<service>-<preview project>.<preview domain>`, such as
  `web-shop-pr12.preview.example.com`, on the port of its first domain.
- **Host ports are dropped.** They would clash with production's on the same
  server. Previews are reached through their domains.
- **Volumes start empty** and are thrown away with the preview: the agent
  labels a preview's Docker volumes and removes labeled volumes that no
  desired workload uses. This makes a project's own database service, such
  as a `postgres` image with a volume, an empty database in each preview.
- **Placement** is ordinary placement; a parent's pinned server is not kept.

Environment variables are built in this order:

1. The parent service's variables.
2. Every mention of a parent service's name on the node network
   (`shop-api`) becomes the preview's (`shop-pr12-api`), and every production
   domain of the project (`api.shop.com`) becomes its preview host. A
   frontend's `API_URL` therefore points at the preview's API, not
   production's. Only whole names are replaced.
3. The project's preview overrides.
4. `SLIPWAY_PREVIEW=true`, `SLIPWAY_PREVIEW_PR` (the pull request number) and,
   for a service with a domain, `SLIPWAY_PREVIEW_URL`.

Anything not overridden, such as a database URL, still points where
production's does. The CLI and the dashboard say so where previews are turned
on.

A change to the parent reaches its previews on the pull request's next push.

### Lifetime

A preview's expiry is its last update plus the project's TTL. slipd checks
once a minute and removes expired previews; a later push to the pull request
makes it again. Removing a preview deletes its services (the agents remove
their containers and volumes), the preview's record and its project, in one
transaction.

### Telling GitHub

Preview builds and deploys set commit statuses on the pull request's commits,
as any build does (ADR-007), under the preview's own context
(`slipway/shop-pr12/web`). When the service has a git token, Slipway also
posts one comment on the pull request listing the preview's URLs and expiry,
edits it when the preview is updated, and edits it again when the preview is
removed. The token then needs write access to pull requests.

## Consequences

- Previews reuse every part of the deploy path, so they are health-gated,
  roll back and show their history and logs like production does.
- A pull request's code runs with production's environment variables unless
  they are overridden. Anyone who can push a branch to the repository and
  open a pull request can read them. That is why forks are excluded, why the
  overrides exist, and why the docs and dashboard warn about it.
- Previews share each server's Docker network with production, as all
  workloads do (ADR-005). Copies use their own names, but nothing stops a
  preview from reaching a production container by its name. Per-project
  networks are future work.
- Previews compete with production for the servers' CPU and memory. The cap
  per project and the TTL bound this; resource limits per preview come later.
- Masked database copies need managed databases (the spec's Data Manager).
  When they exist, the copy step above is where a preview's database is made.
- Only GitHub delivers pull request events for now, like push events.

## Alternatives considered

- **Preview services inside the parent project**, marked with the pull
  request. Every list, name check and network alias would need to tell them
  apart. A project per preview gets all of that for free.
- **Previewing a single service.** Lighter, but a frontend preview would talk
  to production's API, which is rarely what a reviewer wants.
- **Copying no environment variables.** Safest for production's data, but
  every preview would need its whole environment set up before it worked.
- **Previewing pull requests from forks** without production's variables.
  Possible later, with an explicit opt-in per project.
- **GitHub's Deployments API** instead of a comment. It needs a GitHub App
  for the best experience; the comment works with the token services already
  have.

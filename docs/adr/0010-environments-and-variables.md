# ADR-010: Environments, variable references and secrets

- **Status:** Accepted
- **Date:** 2026-12-09

## Context

Comparing DokForge with Dokploy, Coolify, Easypanel, Railway, Render and Vercel
showed one structural gap. Every one of them except Easypanel has
**Project → Environment → Service**: production, staging and pull request
copies are environments of one project. DokForge had only Project → Service,
which forced the first version of previews (ADR-009) to make each preview a
separate project with a reserved name, and to find the services a copy should
talk to by rewriting names inside environment variables.

Two related gaps make copies unsafe or fragile:

- Services find each other through hard-coded host names (`shop-db`). Railway
  (`${{Postgres.DATABASE_URL}}`), Dokploy (`${{project.NAME}}`) and Coolify
  (`{{project.KEY}}`) have reference syntax, so a copy resolves to its own
  services by construction.
- Every variable is copied into previews. Railway's sealed variables, Render's
  `sync: false` and Vercel's environment-scoped variables keep production
  secrets out of copies by default.

## Decision

### Environments

A project has environments. Every project has `production`, made with the
project and never removed; services created without naming an environment go
there, so everything written before this ADR keeps working. Others, such as
`staging`, are made by hand, and previews make their own (ADR-009).

- Names are DNS labels of at most 20 characters. `pr-<number>` and
  `pr-<number>-<number>` are kept for previews.
- A service belongs to one environment. Its name is unique there; the same
  name in two environments is two services.
- **Workload names.** Production keeps `<project>-<service>` and volumes
  `<project>-<volume>`, so nothing running is renamed and no data moves.
  Other environments use `<project>-<environment>-<service>` and
  `<project>-<environment>-<volume>`. Names are not unambiguous on their own
  (project `shop-staging` and environment `staging` of `shop` give the same
  prefix), so placement refuses a service whose workload or volume name is
  already used by another environment. Volumes are still shared within an
  environment, as they were within a project.
- **Making one.** `dok environments create --project shop staging [--from
  production]` makes an empty environment, or copies one: each service's spec,
  source and variables, but not its domains (a domain belongs to one
  service), host ports (they would clash), pin, or secrets. Volumes start
  empty. Copies that build from git build again. As in previews, a variable
  that names one of the source's services literally (`postgres://shop-db/app`)
  is pointed at the copy's (`shop-staging-db`), so a copy cannot reach the
  source's database by accident; references do this without rewriting.
- **Removing one** removes its services. As with `dok rm`, their volumes are
  kept on the servers, except a preview's (ADR-009).
- The API keeps its service URLs and names the environment with
  `?environment=staging`; leaving it out means production, so existing
  clients and scripts keep working. The CLI takes `--environment`, and the
  dashboard puts it in the path: `/services/shop/staging/web`.
- A push to a webhook builds every service in the project, in any
  environment but previews, that builds that repository and branch. One
  webhook per repository is enough: staging building `staging` and production
  building `main` share it.

### Variable references

A variable's value may refer to another service's variable in the same
environment: `${{ db.POSTGRES_PASSWORD }}`. Spaces inside the braces are
optional; the service is a service name, the variable a name of letters,
digits and underscores. References resolve recursively, so a value can refer
to one that itself refers on.

Every service also has these variables, set by DokForge and available to
references:

| Variable | Value |
|---|---|
| `DOKFORGE_PROJECT`, `DOKFORGE_ENVIRONMENT`, `DOKFORGE_SERVICE` | its names |
| `DOKFORGE_PRIVATE_HOST` | the name other services reach it by, from any server: `db.shop.internal`, or `db.staging.shop.internal` outside production ([ADR-016](0016-mesh.md)) |
| `DOKFORGE_PUBLIC_URL` | `https://` and its first domain, when it has one |

So a web service sets
`DATABASE_URL=postgres://app:${{db.POSTGRES_PASSWORD}}@${{db.DOKFORGE_PRIVATE_HOST}}:5432/app`,
and in staging or a preview the same value names that environment's database.

- **Resolution happens at deploy time.** The stored spec keeps the reference;
  the container gets the resolved value. A deploy is made when either the
  spec or the resolved variables change.
- **Changes flow to dependents.** When a service's variables, secrets or
  domains change, or a service is created, DokForge resolves the other
  services of the environment again and deploys those whose variables
  changed, health-gated like any deploy, in the same transaction.
- **Broken references are refused.** Saving a service is rejected if one of
  its references, or another service's reference into it, would point at a
  service or variable that does not exist, or loop back on itself; removing
  a service others refer to is a conflict. A reference that was already
  broken elsewhere, such as one to a secret not yet set in a copied
  environment, resolves to empty with a note and does not block unrelated
  changes. Nothing is ever deployed with a reference left in it.
- Rolling back restores a deploy's spec, references included, and resolves
  them with today's values.

### Secrets

A service's variables can be marked secret (`dok env set --secret web
STRIPE_KEY=...`, or the dashboard). A secret:

- is stored apart from the spec and never returned by the API or shown in the
  dashboard, which lists its name only;
- is never copied into another environment, whether made with `--from` or as
  a preview;
- can be referred to, and can contain references, like any variable;
- is not part of deploy history: a rollback keeps today's secrets.

A name is either a plain variable or a secret, not both.

## Consequences

- Previews become temporary environments (ADR-009 is updated): no reserved
  project names, no parent links between projects, and copies that point at
  their own services because references say so.
- Staging comes for free, with the same safety: copying production never
  copies its secrets.
- Changing a service's first domain now redeploys it, because
  `DOKFORGE_PUBLIC_URL` changes. This narrows ADR-006, where a domain change
  alone was never a deploy: the container's variables now change with it.
  Other domains, and the pin, still are not deploys.
- Containers get five more variables. Services running before this change
  get them on their next deploy, and are not restarted by the upgrade.
- Hard-coded host names keep working within an environment. Copies still
  rewrite them as a safety net (ADR-009), but references are the way to say
  it, and the docs teach them.
- Environment-wide shared variables (Railway's `${{shared.KEY}}`, Coolify's
  scopes) are left for later; references and per-service variables cover the
  copying problem.

## Alternatives considered

- **Previews as separate projects** (the first version of ADR-009). Works,
  but every place that lists projects has to tell previews apart, names are
  reserved, and staging would need the same machinery again.
- **Resolving references when the agent's desired state is built.** Simpler,
  but a change to one service would silently restart others without a
  deploy, history or health gate.
- **A separate Docker network per environment**, so every environment could
  use bare service names. Cleaner, but it changes networking on every node
  and renames production; references give the same isolation for copies
  without that.
- **Encrypting secrets at rest.** The database already holds git tokens and
  webhook secrets in plain text; encrypting all of them with a key held by
  dokd is a separate change.

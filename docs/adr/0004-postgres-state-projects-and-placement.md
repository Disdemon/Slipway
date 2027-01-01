# ADR-004: Postgres state, projects and placement

- **Status:** Accepted
- **Date:** 2026-12-09

## Context

Until now `dokd` kept its state in one JSON file, and operators set
workloads on a server by hand (`dok run --node`). The spec calls for Postgres
as the control plane's store, and for projects and services as what users
manage. Servers should be a detail DokForge takes care of.

## Decision

### Postgres, through pgx

`dokd` stores everything in Postgres 15 or later, using `pgx` with a
connection pool. The JSON file store is removed. `--database-url` (or
`DOKD_DATABASE_URL`) points at the database. For trying DokForge out and for
development, `--dev-postgres` runs a private Postgres inside `dokd`'s data
directory instead (the binaries are downloaded on first use).

Tests start their own throwaway Postgres the same way, and each test gets a
fresh database, so `go test ./...` needs no setup. `DOKFORGE_TEST_DATABASE_URL`
points the tests at an existing server instead.

### Reversible migrations

Migrations are numbered SQL files embedded in the binary, each with an `up` and
a `down` script. `dokd` applies pending migrations at start, each in its own
transaction, holding a Postgres advisory lock so that two `dokd` processes
never migrate at once. Applied versions are recorded in `schema_migrations`.

`dokd migrate status`, `dokd migrate up` and `dokd migrate down [n]` manage
them by hand. Every migration must have a working `down`; CI applies all
migrations, rolls them all back and applies them again. A `dokd` refuses to
start against a database migrated by a newer version than it knows, rather than
run against a schema it does not understand.

### Projects and services

- A **project** groups services. Names are DNS labels of up to 30 characters.
  A `default` project exists from the start.
- A **service** is a workload spec (ADR-003) inside a project, with a name of
  up to 32 characters. On its node it runs as the workload
  `<project>-<service>`, and its volumes become `<project>-<volume>`, so names
  never collide across projects.
- A service may be **pinned** to a node. Otherwise dokd places it.

### Placement

Placement decisions run in a transaction holding an advisory lock, so two
changes never place against the same view of the cluster.

When a service is created or changed, the candidate nodes are:

1. its pinned node, if it has one; otherwise
2. the node it already runs on (services do not move without a reason), then
   every other node, fewest services first, oldest first.

It goes on the first candidate where its host ports do not clash with the
services already there. If none fits, the change is refused with the reason.
If there are no nodes yet, the service is saved unplaced and placed as soon as
a node joins.

Every change bumps the generation of each node it affects (the old and the new
node when a service moves), in the same transaction, and connected nodes are
told at once.

When a node is removed, its services become unplaced. Those without volumes
are placed elsewhere straight away. Those with volumes stay unplaced, because
their data is on the removed node: moving them must be an explicit decision
(pin them to another node). Unplaced services show as such in `dok ps`.

### Interface

The node workload API from slice 2 is replaced by project and service
endpoints. `dok run` keeps its flags and gains `--project` (default
`default`); `--node` now pins. `dok ps` lists services with their node and
status; `dok projects` manages projects.

## Consequences

**Good**

- State is transactional: enrolling a node, consuming its token and placing
  waiting services happen together or not at all.
- Upgrades can be rolled back, and an old `dokd` will not damage a newer
  schema.
- Users think in projects and services; adding a server needs no edits to
  existing services.

**Costs**

- Running `dokd` now needs Postgres (or `--dev-postgres`). The installer will
  set it up.
- Placement is deliberately simple: no CPU or memory accounting or node
  labels yet. Those build on the same transaction. Replicas came later, in
  the same transaction: see ADR-034.
- Nodes that go silent are not failed over automatically; that needs health
  tracking first (v1).
- The job queue (River) is not needed yet and arrives with builds in slice 5.

## Alternatives considered

- **Keeping the JSON store alongside Postgres:** two implementations of every
  query, and the file store cannot do the transactions placement needs.
- **SQLite:** simpler to run, but the spec's HA control plane needs a shared
  database, and migrating users off SQLite later is harder than starting on
  Postgres.
- **A migration library (goose, tern):** workable; the embedded runner is about
  150 lines, has no dependencies and does exactly the locking and version check
  we need.
- **An ORM:** hides the SQL that placement depends on.

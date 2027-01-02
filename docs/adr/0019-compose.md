# ADR-019: Docker Compose files as stacks

**Status:** Accepted

## Context

Most self-hosted apps ship a `compose.yaml`, and people moving from Dokploy,
Coolify or a bare server already have one. The spec asks DokForge to deploy
them. DokForge's own model is Project → Environment → Service
([ADR-010](0010-environments-and-variables.md)), with databases it runs and backs up
([ADR-012](0012-databases.md)) and builds from git
([ADR-007](0007-builds-from-git.md)). Running `docker compose up` on one
server would bypass all of that: no placement, no health-gated deploys, no
mesh names, no backups.

## Decision

**Each Compose service becomes a DokForge service.** A Compose file deploys
into an environment as a *stack*: a name, the file, where it came from, and
the services it made. The services are ordinary services, shown on the
canvas with their stack's name, and everything else (deploys, rollbacks,
logs, metrics, domains, previews) works on them as on any other.

**From a repository, or pasted.** A stack's file is either a path in a
repository's branch (default `compose.yaml`, `compose.yml`,
`docker-compose.yaml` or `docker-compose.yml` at the root) or pasted. From a
repository:

- `build:` services build from the same repository, with the context taken
  relative to the file and kept inside the repository; a pasted file cannot
  build, so those services are left out.
- `${VARIABLES}` come from the `.env` file beside it, as in Compose;
  `env_file:` files are read from the repository.
- A push to the branch applies the file again at the pushed commit, before
  the push's builds are queued, so a service the file just changed is built
  once. Pushes arrive through the GitHub App, or through the webhook of any
  of the stack's built services.

Files are read at the commit through GitHub's API with a token, from
raw.githubusercontent.com without one (no API rate limit), and through the
raw file URLs of GitLab, Gitea and Forgejo elsewhere. Files are capped at
1 MiB.

**Our own parser.** `internal/compose` reads the file with `yaml.v3` rather
than Docker's compose-go loader, so that every key DokForge cannot honour is
named. It supports interpolation (`$$`, `${A:-b}`, `${A-b}`, `${A:?err}`,
`${A:+x}`, and DokForge's `${{service.VAR}}` kept as is), YAML anchors and
`<<` merge keys, `x-` extensions, short and long `ports` and `volumes`,
`command`/`entrypoint`, `environment` and `env_file`, `labels`,
`mem_limit`/`cpus` and `deploy.resources.limits`, `deploy.replicas` (ADR-034), and `profiles` (services
with a profile are left out, as `docker compose up` leaves them). Domains
come from `dokforge.domains` and `dokforge.port` labels, or from Traefik
`Host(...)` rules and its load balancer port.

**Warn and continue.** Anything DokForge does not run (bind mounts, tmpfs,
`user`, `healthcheck`, `depends_on` conditions,
`networks`, build secrets from files, `configs`, a volume shared by several
services, and so on) is a warning on the stack and the rest deploys.
`build.args` and build secrets from the environment become build variables
(ADR-049). Keys
that make no difference here (`restart: unless-stopped`, `container_name`,
`networks`, `expose`, `logging`) are quiet. Names DokForge does not allow,
such as `worker_jobs`, are changed (`worker-jobs`) with a warning. Only a
file that does not parse, or has no service DokForge can run, is refused.

**Databases become managed databases.** `postgres` with a
`POSTGRES_PASSWORD`, `mysql` with a `MYSQL_ROOT_PASSWORD`, and `redis` with
`--requirepass` become databases DokForge runs, at the image's major version,
with the file's passwords as their secrets (on creation only; DokForge keeps
them after) and backups once storage is set. A managed Postgres keeps the
image's default user and database, `postgres`, unless the file names
others, so the file's connection strings keep working. Two cases stay plain
services, with a warning that they have no backups: a database without a
password (DokForge's databases always have one, and the services using it
connect without), and MariaDB, since DokForge runs MySQL and the two
diverge.

**The file wins, but never deletes.** Applying a file makes or changes each
of its services to match it; what the file does not say stays as it was: the
node a service is pinned to, its domains when the file sets none, and a
health check when the file has none. A service the file no longer has keeps
running, marked as removed from the file, for its owner to remove; deleting
production data because a line moved is the wrong default. A stack never
takes over a service it did not make: a file naming one is applied without
it, with a warning. Removing a stack keeps its services.

**Where.** `PUT /api/v1/projects/{project}/stacks/{name}` (with `git` or
`content`), `POST .../stacks/{name}/apply`, `GET` and `DELETE`;
`dok compose up -f compose.yaml | --git URL [--branch] [--path]`,
`dok compose`, `show`, `apply` and `rm`; and a **Compose file** choice
under Create in the dashboard, with each stack's warnings, removed services
and file over the canvas. Preview environments copy a stack's services, not
the stack.

## Consequences

- Moving an existing app onto DokForge is one command, and what did not carry
  over is spelled out instead of silently dropped.
- Services keep working with DokForge's own tools, so a stack is never a
  second, lesser kind of deployment.
- Removed services need a manual `dok rm`; a stack can accumulate them if
  nobody looks. The dashboard and `dok compose show` list them.
- Compose features without a DokForge counterpart (bind mounts, shared
  volumes across servers, `depends_on` ordering) are warnings, not
  emulations; the warnings say what to change.

## Alternatives considered

- **Run `docker compose` on one server.** Simple, exact, and outside every
  DokForge feature: no placement, rollbacks, mesh names or backups.
- **compose-go, Docker's loader.** Complete, but it normalizes the file and
  drops what it does not model, so DokForge could not say what it ignored,
  and it pulls in a large dependency tree.
- **Delete services removed from the file.** Matches `docker compose up
  --remove-orphans`, but one bad push could drop a database.

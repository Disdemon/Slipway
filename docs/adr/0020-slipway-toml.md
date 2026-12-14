# ADR-020: slipway.toml, slip up and slip eject

**Status:** Accepted

## Context

The spec promises "config as code, with an exit": one `slipway.toml` per
project, GitOps, and `slip eject` to plain Docker Compose. Compose stacks
([ADR-019](0019-compose.md)) already turn a file into services, keep them in
step with a branch, and say what they leave out. What was missing was
Slipway's own format, which can say everything Slipway does (databases with
backups, domains, health checks, the node to run on, secrets by name), a way
to deploy a folder on a laptop without a repository, and a way out.

## Decision

**A slipway.toml is a stack of its own kind.** A stack now has a kind,
`compose` or `slipway`; a slipway.toml is applied exactly as a Compose file
is: the file wins but never deletes, services it drops stay running and are
listed as removed, and a stack never takes over a service it did not make.
A file in a repository (`slip compose up --git URL --path slipway.toml`, or
the dashboard's Compose choice with that path) is applied again on every
push to its branch, so the repository is the source of truth. Changes made
in the dashboard are not written back to git; `slip export` writes the
environment as a slipway.toml to commit by hand.

```toml
project = "shop"

[services.web]
build = "."                         # this folder, uploaded by slip up
domains = ["shop.example.com"]
env = { DATABASE_URL = "${{db.DATABASE_URL}}" }
secrets = ["STRIPE_KEY"]            # set with slip env set --secret
memory = "512M"
health = { path = "/healthz", timeout = "90s" }

[services.worker]
git = { repository = "https://github.com/acme/shop", branch = "main", context = "worker" }
command = ["bin/worker"]

[services.adminer]
image = "adminer:4"
ports = ["8081:8080"]

[databases.db]
engine = "postgres"
version = "17"
backup = "daily"                    # hourly, daily or weekly
keep = 14
```

**The format.** `project`, then `[services.NAME]` with one of `image`,
`build` (a folder) or `git`, and `dockerfile`, `builder`, `command`, `env`,
`secrets`, `domains` (`host[:port]`), `ports` (`[ip:]host:container[/udp]`),
`volumes` (`name:/path[:ro]`), `memory`, `cpus`, `node`, `health` and
`domain_rules` (a domain's redirects, basic auth users and response headers,
[ADR-053](0053-domain-rules-and-maintenance.md)); and
`[databases.NAME]` with `engine`, `version`, `backup`, `keep`, `env`,
`memory`, `cpus` and `node`. Unlike Compose, the file is checked strictly:
an unknown key is an error with its line, since a typo here silently
changing production is worse than a refused file. Secrets are named, never
valued; a named secret that is not set is a warning that prints the
command to set it.

**slip up uploads what it builds.** `slip up` reads `./slipway.toml`, makes
the project if needed, and for each service with `build = "folder"` packs
the folder (without `.git`, and without what `.slipwayignore`, or else
`.gitignore`, names) into a gzipped tar with fixed times and modes, so the
same files make the same archive. It uploads each folder once to
`POST /api/v1/sources`, which checks the archive (at most 200 MiB gzipped,
2 GiB and 200,000 entries unpacked, no paths outside it) and stores it
under its SHA-256 at `DATA_DIR/sources`. The stack is applied with each
service's digest, which is the build's commit: an unchanged folder is not
built again. A builder fetches the archive from the control plane over the
agent's gRPC stream (`GetBuildSource`), unpacks it with `os.Root`, and
builds it with BuildKit's local context, through its Dockerfile or
Railpack, as a git build would be. Sources no stack or recent build uses
are removed after an hour. A file in a repository has no uploads: its
`build` folders resolve inside the repository instead.

**Pruning is opt-in.** `slip up --prune` removes the services the file no
longer has, after asking (`--yes` skips the question), since a removed
database takes its data with it.

**slip eject writes the way out.** `slip eject` writes a folder that runs
the environment with Docker alone: a `docker-compose.yml` (images, builds
from git at the last built commit, volumes, ports, limits, and network
aliases so `db.shop.internal` and the short names keep resolving), a
`Caddyfile` and a `caddy` service for the domains, a `.env` holding each
service's variables, and `backup/backup.sh` and `backup/restore.sh` using
each engine's dump and restore commands. References such as
`${{db.DATABASE_URL}}` are resolved, to `${DB_DATABASE_URL}` where they
hold a secret. Secrets' values are left blank unless `--with-secrets` is
given. What cannot be carried over (uploaded source, Railpack builds,
private repositories, health checks) is listed as notes. The dashboard's
**Export or eject** shows both files and downloads them.

**Where.** `slip up [-f file] [--prune]`, `slip validate`, `slip export`
and `slip eject [--with-secrets] [-o dir]`; `POST /api/v1/sources`,
`GET /api/v1/projects/{project}/manifest?environment=` and
`POST /api/v1/projects/{project}/eject`; `kind` and `uploads` on
`PUT .../stacks/{name}`.

## Consequences

- A project can live in its repository, including its databases and
  domains, and a folder on a laptop deploys without a repository at all.
- Uploaded services cannot be rebuilt from git: an environment copy reuses
  their image, and eject asks for their source to be put back.
- Builders bind-mount their source folder into the BuildKit container, so
  the BuildKit daemon is recreated once after upgrading.
- Ejected Railpack builds need a Dockerfile; ejected backups need to be
  scheduled (cron) by whoever runs them.

## Alternatives considered

- **YAML, or Compose with `x-slipway` extensions.** One file for both, but
  Compose cannot name databases with backups or health-gated deploys
  without extensions everywhere, and YAML's implicit types ("no", "3.10")
  bite in config. TOML is explicit and short for this shape.
- **Write dashboard changes back to git.** True two-way sync needs a bot
  with write access and conflict handling; export now, sync later.
- **Delete services the file drops.** One bad push could drop a database;
  `--prune` makes it a deliberate act.
- **Upload through the git server or a registry.** A tarball to the control
  plane needs nothing on the laptop but `slip`, and the builder already
  talks to the control plane.

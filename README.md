# Slipway

A self-hosted platform for deploying apps, databases and services on your own
servers, with an AI infrastructure assistant that works under permission
controls you set.

> **Status: pre-alpha.** Nothing here is usable yet. Follow along or help shape it.

**Docs:** [disdemon.github.io/Slipway](https://disdemon.github.io/Slipway/): install, guides, the CLI
reference and the architecture decisions.

## What makes it different

- **Agents, not an orchestrator.** Each server runs `slip-agent`, which dials out
  to the control plane and reconciles the node to a signed desired state. Apps
  keep running if the panel goes down. See [ADR-001](docs/adr/0001-no-orchestrator-in-core.md).
- **Safe deploys by default.** Health-gated blue/green deploys with automatic
  rollback, and preview environments with masked database clones.
- **Backups you have tested.** Scheduled restore drills and point-in-time
  recovery for Postgres.
- **Config as code, with an exit.** One `slipway.toml` per project, two-way
  GitOps sync, and `slip eject` to plain Docker Compose plus a Caddyfile.
- **An assistant you can trust with production.** Typed tools in risk tiers,
  a policy engine, plan → approve → act → verify, a full audit log and undo.

## Install

On a fresh Ubuntu 22.04/24.04 or Debian 12 server (amd64 or arm64), with a
DNS name pointing at it:

```sh
curl -fsSL https://raw.githubusercontent.com/Disdemon/Slipway/main/deploy/install.sh | sudo sh -s -- --domain slip.example.com --email you@example.com
```

It installs Docker if needed, runs Postgres in a container and slipd and
slip-agent under systemd, and serves the dashboard at `https://slip.example.com`
through the server's own edge proxy. It ends by printing a setup code: open the
dashboard and enter it to make the owner account. Without `--domain` the
dashboard is at `<server-ip>.sslip.io`. To add a server, run `slip token create`
and paste the command it prints on the new server. Run the installer again to
upgrade. See [ADR-015](docs/adr/0015-install.md).

Servers join a WireGuard mesh, so services reach each other by name from any
server: `db.shop.internal` in production, `db.staging.shop.internal` in
staging. Each project's environment sees only its own services. Every server
needs UDP port 51820 reachable from the others (the installer opens it in
ufw; open it in your cloud firewall too). See [ADR-016](docs/adr/0016-mesh.md).

Builders keep the images they build in a private registry on the mesh, so a
service built from git runs on any server. See [ADR-017](docs/adr/0017-registry.md).

Servers delete old images daily, and whenever the disk passes 80% full,
keeping the last 3 deploys of each service so rollbacks stay instant. The
build cache is capped at 20% of the disk. Each server's card shows the last
cleanup and a "Clean up now" button (or run `slip nodes prune <node-id>`).
See [ADR-025](docs/adr/0025-image-cleanup.md).

Every secret slipd stores (service secrets, git tokens, API keys, the SMTP
password, TOTP secrets…) is encrypted in the database with a key per project,
wrapped by the master key in `/etc/slipway/master.key`. **Back that file up
with your database backups**: without it the secrets cannot be read. To
replace it, stop slipd and run `slipd keys rotate`. See
[ADR-027](docs/adr/0027-secrets-at-rest.md).

An audit log records every change made through the dashboard, the CLI or the
API, sign-ins, reads that reveal secrets, and what Slipway did on its own,
with secret values left out. Entries are hash-chained so a changed or missing
one shows. See it in Settings → Audit log, on each project's Activity tab, or
with `slip audit` (and `slip audit verify`, `slip audit export`). See
[ADR-028](docs/adr/0028-audit-log.md).

Open a shell in a running container from a service's Shell tab, or with
`slip shell web` (`slip shell web -- rails db:migrate` for one command).
Database services also get their own client, signed in: psql, mysql,
mariadb, mongosh or redis-cli (`slip shell --console db`). Developers and
Admins can open them; the audit log keeps who did, and each line typed. See
[ADR-032](docs/adr/0032-container-shell.md).

Run commands on a schedule from a service's Cron tab, or with
`slip cron add --schedule '0 3 * * *' --timezone Europe/Berlin web report -- ./report`.
Each run gets a fresh container from the service's image, with its
variables, volumes and private network, so it works while the service
redeploys and in images without a shell. Each job chooses whether a run that
comes due while the last one is still going is skipped, queued, or replaces
it. Jobs have a timeout and retries. Runs keep their output and exit code
for 30 days (`slip cron runs`, `slip cron logs`). Failed, skipped and missed
runs alert. `slip cron run --wait` runs a job now and exits with its code.
See [ADR-033](docs/adr/0033-cron-jobs.md).

Run a service on several servers with `slip scale web 3`, the Replicas
setting, `replicas = 3` in slipway.toml or Compose's `deploy.replicas`.
Each replica gets its own server while there are enough. Every server
running one serves the service's domains and shares requests among all the
replicas, so point the domains' DNS at each of them. Deploys reach the
replicas one at a time, each passing its health check first; if one fails,
they all roll back. A server that is offline for two minutes has its
replicas started on the others, and they spread out again when it is back.
A service with volumes, and a database, runs as one. See
[ADR-034](docs/adr/0034-replicas.md).

Open a database to the internet, for a GUI client or an app hosted
elsewhere, from its Database tab or with `slip db public on db`. Slipway
picks a port from 20000–29999 on the database's server, keeps it while the
port is open, and turns on the database's own TLS with a certificate it
makes, so `sslmode=require` works and clients that check the server can
trust that certificate (`slip db public --cert-out db.crt db`). An optional
allowlist of IPv4 addresses and networks (`--allow 203.0.113.7`) drops
everyone else at the server's firewall. Services in the environment keep
connecting privately. Only Admins open or close a port, and the audit log
records it. See [ADR-036](docs/adr/0036-public-databases.md).

Add your team in Settings → Members or with `slip members add`. Each member is
an Admin (runs servers, members and settings), a Developer (ships apps) or a
Viewer (looks), and an Admin can limit a Developer or Viewer to some projects.
Members start with a temporary password they change at first sign-in.
Developers can set secrets but not read them back, and one switch makes
two-factor sign-in required for everyone. See
[ADR-031](docs/adr/0031-teams-and-roles.md).

Members can sign in with **Google, GitHub or any OpenID Connect provider**
(Authentik, Keycloak, Okta, Entra ID…), and with **passkeys**:
- Make an OAuth app at the provider, then paste its client ID and secret in
  Settings → Single sign-on. Slipway shows the callback URL to register.
- A member's provider account links by a verified email they have here.
  People at your email domain, or in your GitHub organisation, can join on
  their own as Viewers or Developers, if you allow it.
- Settings → Passkeys adds one: it signs in with no password or code, and it
  can stand in for the authenticator code after a password.
- **Require single sign-on** turns off passwords for everyone but the owner.

```sh
echo "$GITHUB_SECRET" | slip sso set github --client-id Iv1.abc --client-secret-stdin --join-orgs acme
slip sso                                            # providers and their callback URLs
slip members add --sso --role developer sam@example.com
slip sso require on
echo "$SLIP_TOKEN" | slip login --token-stdin       # the CLI, for members with no password
```

SSO and passkeys work at the dashboard's own address (`--public-url`, which
the installer sets). See [ADR-045](docs/adr/0045-sso-and-passkeys.md).

Slipway upgrades itself from Settings → Slipway version, `slip upgrade latest`,
or `sudo slipd upgrade` on the server. slipd saves its database first; if the
new version is not healthy, the old one comes back on its database as it was.
Then the servers' agents upgrade, one server first and the rest in waves, each
rolling back on its own if it does not come back healthy. See
[ADR-029](docs/adr/0029-self-upgrade.md).

slipd backs itself up every night once Settings → Control-plane backup is on:
its database, the master key and the cluster CA, encrypted to a recovery key
that only you keep, in the same S3 bucket as database backups. If its server
is lost, `install.sh --restore` on a new one brings the control plane back,
and the other servers reconnect to it. See
[ADR-030](docs/adr/0030-control-plane-backup.md).

## Components

| Path | What it is |
|------|------------|
| `cmd/slipd` | Control plane: API, state (Postgres), job queue |
| `cmd/slip-agent` | Node agent: reconciles containers, edge proxy and mesh |
| `cmd/slip` | CLI |
| `internal/` | Shared packages (`api`, `state`, `reconcile`, `build`, `proxy`, `mesh`, `data`, `observe`, `ai`, `auth`) |
| `proto/`, `gen/` | Agent protocol (gRPC) and its generated Go code |
| `tools/` | Pinned code-generation tools, run with `go tool -modfile=tools/go.mod` |
| `web/` | Control Center dashboard (React, TypeScript, Vite, Tailwind) |
| `templates/` | One-click app templates |
| `catalogue/` | Community template catalogue, and the Coolify importer |
| `deploy/` | Install scripts and dev environment |
| `docs/` | Documentation and [architecture decisions](docs/adr/) |
| `site/` | The website: landing page and docs ([ADR-046](docs/adr/0046-website.md)); `make site` builds it |
| `test/e2e/` | End-to-end tests |

## Development

Requirements: Go 1.26+, Node 24+, pnpm, and Docker on the nodes.

Run a control plane and join this machine to it as a node:

```sh
make web                                       # build the dashboard that slipd embeds
go run ./cmd/slipd --dev-postgres --data-dir ./.dev/slipd   # API and dashboard on 127.0.0.1:7070, agents on :7443
# open http://127.0.0.1:7070 and make the owner account with the setup code slipd logs
go run ./cmd/slip login                        # signs the CLI in; the token goes in your config folder
go run ./cmd/slip token create                 # prints a join command
go run ./cmd/slip-agent join --server localhost:7443 --token <token> --data-dir ./.dev/agent
go run ./cmd/slip-agent run --data-dir ./.dev/agent
go run ./cmd/slip nodes                        # the node shows as connected
go run ./cmd/slip run --name web --image nginx:1.27 -p 8080:80
go run ./cmd/slip ps                           # running, once the image is pulled
go run ./cmd/slip projects create shop         # services live in projects ("default" otherwise)
go run ./cmd/slip run --name app --image nginx:1.27 --domain app.localhost
curl -k https://app.localhost/                 # through the node's Caddy edge proxy
go run ./cmd/slip run --name app --image nginx:1.28 --domain app.localhost   # waits for the health check
go run ./cmd/slip deploys app                  # deploy history
go run ./cmd/slip rollback app                 # back to the previous deploy that succeeded
go run ./cmd/slip nodes builder <node-id>      # let this node build images from git
go run ./cmd/slip run --name site --git https://github.com/you/site --domain site.localhost
go run ./cmd/slip deploy site                  # build the branch head again and deploy it
go run ./cmd/slip builds site                  # build history; --log N for one build's log
go run ./cmd/slip env set app LOG_LEVEL=debug  # change variables, as a health-checked deploy
go run ./cmd/slip ps --watch                   # live status, updated as things change
go run ./cmd/slip environments create --from production staging   # a copy of production, without its secrets
```

The Control Center at http://127.0.0.1:7070 shows every server, project,
service and domain with live status, a tab per environment, and a button to
make one. A service's page says why it is unhealthy, and has its deploy and
build history, build logs, its variables and secrets, and buttons to
redeploy, build and roll back. Press Ctrl+K (⌘K) to
jump to anything, or to redeploy, build, roll back, back up or diagnose a
service without leaving the keyboard ([ADR-024](docs/adr/0024-palette-actions.md)). Instead of the setup code, `slipd admin create --email
you@example.com` makes the account from the server's shell, and `slipd admin
password` resets a password. Turn on two-factor sign-in in Settings: after
that, the dashboard and `slip login` ask for a code from an authenticator
app, and ten one-time recovery codes stand in for a lost phone (see
[ADR-022](docs/adr/0022-totp.md)). For CI, make an API token in Settings or with
`slip tokens create ci`, and pass it as `SLIP_TOKEN`. slipd serves plain HTTP
on 127.0.0.1 by default: to reach it from elsewhere, put it behind an HTTPS
proxy, or pass `--tls-cert` and `--tls-key`. See
[ADR-008](docs/adr/0008-control-center-auth-and-events.md).

Every change to a service is a deploy. The new container takes traffic only
once it passes its health check (`--health-path`, `--health-port`,
`--health-timeout`, or a sensible default). If it fails, the previous version
keeps serving and the service rolls back to it. See
[ADR-006](docs/adr/0006-health-gated-deploys-and-rollback.md).

A service can come from a git repository instead of an image: Slipway builds
its Dockerfile with BuildKit on a node marked as a builder (capped at
`--cpus` and `--memory`, half the node by default), and deploys each build
like any other change. A repository without a Dockerfile builds anyway:
Railpack detects the language (Node, Python, Go, PHP, Ruby, Java, static
sites and more) and the image listens on `PORT=80`. `--builder` picks one
way; see [ADR-018](docs/adr/0018-zero-config-builds.md). `slip webhook site` prints a webhook for the repository
so every push to the branch builds and deploys; serve it with
`slipd --hooks-addr :8080 --public-url https://slip.example.com` behind HTTPS.
A token (`--git-token-stdin`) reaches private repositories and marks GitHub
commits with each build's status. See [ADR-007](docs/adr/0007-builds-from-git.md).

A Docker Compose file deploys as a stack: `slip compose up -f compose.yaml`,
or `slip compose up --git https://github.com/you/app` for one in a
repository, whose `build:` services build from it and whose pushes apply the
file again. Each Compose service becomes a Slipway service, and a Postgres,
MySQL, MariaDB, MongoDB or Redis with a password becomes a database with
backups. Whatever
Slipway cannot run is left out with a warning, and services the file drops
keep running until you remove them. See
[ADR-019](docs/adr/0019-compose.md).

A `slipway.toml` describes a project in Slipway's own terms: services built
from a folder, a repository or an image, databases with their backups,
domains, health checks and secrets by name. `slip up` applies it, uploading
the folders it builds, so a project deploys straight from a laptop; in a
repository (`slip compose up --git URL --path slipway.toml`) every push
applies it again. `slip up --prune` removes the services the file dropped.
`slip export` writes an environment as a slipway.toml, and `slip eject`
writes a `docker-compose.yml`, a `Caddyfile`, a `.env` and backup scripts
that run it without Slipway. See [ADR-020](docs/adr/0020-slipway-toml.md).

Twenty maintained templates deploy an app and its databases in a step:
Plausible, Umami, Ghost, WordPress, n8n, Uptime Kuma, Gitea, Vaultwarden,
RustFS, Metabase, Grafana, Nextcloud, Directus, listmonk, NocoDB,
Meilisearch, PocketBase, Excalidraw, Mattermost and Paperless-ngx.
`slip templates deploy --project blog --domain blog.example.com ghost`, or
**Create → Template** in the dashboard. CI deploys each one every week, and
Renovate keeps their images current. See [templates/](templates/) and
[ADR-021](docs/adr/0021-templates.md).

About 180 more community templates come from template catalogues. They are
listed in the same gallery, marked untested, and show the images and volumes
they run before you deploy one. Slipway's own catalogue is converted from
Coolify's templates and kept in [catalogue/](catalogue/). Admins can turn it
off, or add other catalogues by URL under **Settings → Template catalogues**
or with `slip templates catalogues add`. Slipway fetches each one every hour.
`slip templates deploy --untested slipway/plane` deploys one. See
[ADR-038](docs/adr/0038-community-templates.md).

Connecting GitHub replaces the webhook and the token. In the Control Center's
Settings, **Create GitHub App** makes a GitHub App that belongs to you (on your
account or an organization), then installs it. From then on the repositories it
reaches appear when you create a service, private ones build, pushes and pull
requests arrive without a webhook per repository, and each commit and pull
request shows its build and a GitHub deployment linking to the service. The app
needs `--public-url`, so GitHub can deliver its events; `slip github` shows it
and `slip github repos` lists its repositories. See
[ADR-011](docs/adr/0011-github-app.md).

GitLab (gitlab.com or your own), Gitea, Forgejo and Bitbucket Cloud connect
with an access token, once per host: Settings → **Git hosts**, or
`echo $TOKEN | slip git connect gitlab --url https://git.example.com --token-stdin`.
Their repositories then appear when you create a service, private ones build,
Slipway adds its webhook to each repository it builds, and commits and merge
requests show their builds and preview links. A webhook pasted by hand works
too, in any host's format: `slip webhook site` names the fields. See
[ADR-035](docs/adr/0035-git-hosts.md).

A project's services run in environments. Every project has `production`;
`slip environments create staging --from production` copies its services and
variables into another, with its own volumes and names, and builds the copies
from git. Commands take `--environment staging` to act there. A variable can
refer to another service's in the same environment, so copies point at their
own services without editing anything:

```sh
slip env set --secret db POSTGRES_PASSWORD          # a secret: the value is read from stdin and never shown again
slip run --name web --image you/web \
  -e 'DATABASE_URL=postgres://app:${{db.POSTGRES_PASSWORD}}@${{db.SLIPWAY_PRIVATE_HOST}}/app'
```

When a variable changes, the services that refer to it deploy again. Secrets
are never copied into another environment or a preview: set them in each.
Every service also gets `SLIPWAY_PROJECT`, `SLIPWAY_ENVIRONMENT`,
`SLIPWAY_SERVICE`, `SLIPWAY_PRIVATE_HOST` and `SLIPWAY_PUBLIC_URL`. See
[ADR-010](docs/adr/0010-environments-and-variables.md).

Slipway also runs databases: PostgreSQL, MySQL, MariaDB, MongoDB and Redis
([ADR-026](docs/adr/0026-mongodb-and-mariadb.md)). It picks the image,
the data volume and the health check, generates the passwords as secrets, and
gives the database a connection URL other services refer to:

```sh
slip db create --project shop --backup daily db                       # or --engine mysql|mariadb|mongodb|redis
slip env set --project shop web 'DATABASE_URL=${{db.DATABASE_URL}}'   # REDIS_URL for Redis, MONGO_URL for MongoDB
echo $S3_SECRET | slip backups storage set --endpoint https://s3.us-east-1.amazonaws.com   --bucket my-backups --access-key AKIA...                            # where backups go, once
slip backups --project shop db                                        # list; slip backups now|restore|download ...
```

Backups go to an S3-compatible bucket (AWS S3, R2, B2, MinIO): hourly, daily or
weekly, keeping the last 7 by default, or on demand, and any can be restored or
downloaded. The node dumps the database inside its container and uploads it
through a link slipd signs for that one file, so the bucket's keys stay with
slipd. A copied environment or a preview gets its own, empty database with new
passwords. In the Control Center, **Create → Database** does the same, and a
database's **Database** tab has its connection reference and backups. See
[ADR-012](docs/adr/0012-databases.md).

Volumes are backed up the same way: a service's volumes go into one
`.tar.gz` in the same bucket, with a folder per volume and owners and
permissions kept, on a schedule or on demand. Files are copied while it
runs, or with the service stopped for the copy, for files such as SQLite
databases. A restore backs up what is there first, then stops the service,
replaces its volumes' contents and starts it again:

```sh
slip backups schedule --project shop --every daily --stop uploads     # --every off for only when asked
slip backups now --project shop uploads
slip backups restore --yes --project shop uploads 4
```

A service with volumes has a **Backups** tab for the same. See
[ADR-037](docs/adr/0037-volume-backups.md).

Every database's newest backup is **restored and checked** each day.
- The backup is restored into a throwaway container on the database's own
  server, with no network.
- The drill checks that the copy has the tables the backup had and about as
  many rows. You can add your own query that must return true.
- A failed drill turns the badge red and sends **Restore drill failed**.
  The **Database** tab shows when a restore was last verified.

Postgres databases can also be restored to **any minute of the last 7 days**.
- Slipway ships the write-ahead log to your bucket about every minute, with
  a base backup each night.
- It restores into a new database beside the old one. One switch points the
  services at it.

```sh
slip drills --project shop db                          # when a restore was last verified, and the drills
slip drills schedule --project shop --check "SELECT count(*) FROM orders" db
slip pitr on --project shop --keep 14 db
slip pitr restore --project shop --to 2026-12-13T09:41:00Z --as db-before db
slip pitr switch --yes --project shop db-before        # point the services at it and redeploy them
```

See [ADR-042](docs/adr/0042-restore-drills-and-pitr.md).

When something fails, Slipway can ask Claude why, with your own Anthropic API
key. It reads the service's recent deploys, what changed, the build log and
the container's output, with secrets taken out, and explains what went wrong.

Then it proposes a fix: at most five safe, undoable steps (restart, roll
back, scale, set or remove a plain variable).
- Outside production the fix runs on its own.
- In production someone approves it, unless an Admin's policy says
  otherwise (for example, restarts are fine during working hours).
- When an alert fires, Slipway starts this investigation at once, and the
  alert links to it.
- Every step is audited as the AI's, checked against the deploy it made,
  and can be undone.

```sh
echo $ANTHROPIC_API_KEY | slip ai set      # once; or Settings → AI diagnosis
slip logs --project shop web               # the end of a service's output
slip diagnose --project shop web           # why did the last deploy or build fail?
slip ai plans                              # fixes waiting for approval
slip ai approve --project shop 12          # run one; slip ai undo puts it back
slip ai policies add --environment production --tools restart_service \
  --mode auto --days mon-fri --from 09:00 --to 18:00 --time-zone Europe/Berlin
```

In the Control Center, a service has a **Logs** tab, and a failed deploy has
a **Diagnose** button, and the sidebar has an **Approvals** inbox. Each
diagnosis keeps the exact text that was sent. See
[ADR-013](docs/adr/0013-ai-diagnosis.md) and [ADR-039](docs/adr/0039-ai-actions.md).

AI agents such as Claude Code, Cursor or Claude Desktop can deploy and
inspect through Slipway's **MCP server**.
- Agents can list services, read logs and metrics, diagnose, deploy
  templates and back up.
- Their changes (restart, roll back, scale, variables, a new image) become
  plans under the same policies. So in production a person approves them,
  and an agent can never approve its own.
- Give an agent a token no wider than it needs: read-only, a few projects,
  an expiry.

```sh
claude mcp add slipway -- slip mcp                     # an agent on this computer, as your slip login
slip tokens create claude --project shop --expires 30d # or a narrower token: SLIP_TOKEN=… slip mcp
```

Agents elsewhere connect to `https://<your dashboard>/mcp` with
`Authorization: Bearer <token>`. See [ADR-040](docs/adr/0040-mcp-server.md).

Every server sends its CPU, memory, disk and network, and each service's, once
a minute; Slipway keeps 7 days. Built-in alert rules (a service down, a failed
deploy or backup, a restart loop, a server offline, a full disk, memory near
its limit) tell Discord, Slack, email or a signed webhook when something breaks
and when it recovers, and each channel can pick which rules it gets. Email goes
through an SMTP server you set once in Settings.

```sh
slip logs -f --grep error --project shop web           # follow a service's output, matching lines only
slip metrics --project shop --range 24h web            # CPU, memory and network; --node ID for a server
slip alerts channel add --discord https://discord.com/api/webhooks/...
slip alerts channel add --email ops@example.com --rules service_down,backup_failed
slip alerts                                            # what is firing; slip alerts rules to switch rules off
```

In the Control Center, a service has a **Metrics** tab, a server's card shows
its charts, and **Alerts** lists what is firing, the rules and the channels.
See [ADR-014](docs/adr/0014-observability.md) and
[ADR-023](docs/adr/0023-slack-and-email-alerts.md).

Every domain a service serves is **checked from outside**, by your other
servers and by any probes you run elsewhere.
- Each check records the status, response time and certificate expiry.
- A check is down after two failures in a row from most places. Then
  **Site down** alerts your channels and an incident opens; it closes
  when the site recovers.
- Add your own HTTP, keyword and TCP checks too, for addresses Slipway
  doesn't host.
- **Status pages** show the checks you pick, on their own domains, with
  90 days of uptime and incidents.

```sh
slip uptime                                            # every check: status, latency, 24h and 30d uptime
slip uptime add --keyword "Welcome" https://docs.example.com/
slip uptime set --path /healthz 4                      # a domain's check, on its health endpoint
slip probes create fra-1                               # then run the printed command on a VPS elsewhere
slip incidents open --page 1 --title "Database upgrade" --impact maintenance --message "Back by 10:00 UTC"
```

In the Control Center, **Uptime** lists the checks with their daily bars,
and has the status pages, incidents and probes. See
[ADR-041](docs/adr/0041-uptime.md).

Each project's **Activity** tab is its timeline: what changed and what
broke, newest first, for every member.
- **Changes:** deploys and rollbacks, settings changes, scaling, restores,
  AI plans and cron job edits.
- **Breakages:** alerts with how long they fired, failed backups and drills,
  and failed, timed-out or missed cron runs.
- Each change says what changed by name, never a value: "image 1.27 → 1.28",
  "set variable DATABASE_URL", "replicas 2 → 3".
- Admins also see who made each change and from where.

A service's charts mark each deploy and change with a dashed line, and each
alert with a red band. Hover one to see what changed. A server's charts do the
same for its services.

```sh
slip timeline --project shop                           # the newest 30 events
slip timeline --project shop --service web --since 24h
```

See [ADR-043](docs/adr/0043-project-timeline.md).

Slipway can make servers for you at **Hetzner** or **DigitalOcean**:
- Save an API token in Settings, then **Create server** on the Servers page.
  Pick a region, a size (with its monthly price) and an image.
- The server installs slip-agent and joins on its own in a few minutes.
- Removing it moves its services, then destroys it at the provider, unless
  you keep it. Servers you added yourself are never touched there.

With a **Cloudflare** token, every domain in your zones gets A and AAAA
records to the servers that serve it, kept up to date as services move and
scale.
- Slipway never changes a record it did not create; it reports a conflict
  instead.
- Records are DNS-only, with a per-domain switch for Cloudflare's proxy.

slipd also issues **wildcard certificates** through Cloudflare's DNS, renews
them, and sends them to the servers that need them. A preview domain gets its
`*.domain` on its own.

```sh
echo "$HCLOUD_TOKEN" | slip cloud token set hetzner
slip cloud options --region fsn1 hetzner                            # sizes and monthly prices
slip cloud create --provider hetzner --region fsn1 --size cx22 web-2
slip nodes remove web-2-node-id                                     # moves services, then destroys it
echo "$CF_TOKEN" | slip dns token set                               # Zone:Read + DNS:Edit
slip dns                                                            # what Slipway did for each domain
slip certs add '*.apps.example.com'
```

See [ADR-044](docs/adr/0044-cloud-servers-dns-and-wildcards.md).

With previews on, each pull request into a git service's branch gets a
temporary environment, `pr-<N>`: a copy of production (or `--base`), built
from the pull request and served at `<service>-<project>-pr-<N>.<domain>`:

```sh
slip previews enable --project shop --domain preview.example.com   # point *.preview.example.com at your servers, unless Slipway manages its DNS
slip previews env set --project shop STRIPE_KEY=sk_test_...         # variables every preview gets
slip previews                                                      # list them; slip previews rm shop/pr-12 removes one
```

The webhook must also send pull request events. A preview is updated on each
push, removed when its pull request closes or after `--ttl` (72h) without a
push, and capped at `--max` (5) per project; with a token, Slipway keeps one
comment on the pull request with its links. Previews start with empty volumes
and have the base's variables, with references resolved to the preview's own
services, but **none of its secrets**: keep production credentials as secrets
and previews cannot reach them. A plain variable such as an external
`DATABASE_URL` is copied as it is, and the Control Center warns about ones
that look like credentials. Pull requests from forks get a preview only with
the GitHub App, and only when their author can write to the repository. See
[ADR-009](docs/adr/0009-preview-environments.md).

Each node runs Caddy as its edge proxy on ports 80 and 443 (so services cannot
publish those), with automatic HTTPS for every `--domain`. Point a domain's DNS
at the node that runs the service; `slip ps` shows which one. Pass
`slipd --acme-email you@example.com` so the certificate authority can reach
you. Names under `.localhost` get certificates from Caddy's own CA.

slipd keeps its state in Postgres 15 or later. `--dev-postgres` runs a private
one inside the data directory (downloaded on first use); to use your own, pass
`--database-url postgres://...` instead; `make dev-db` starts one at
`postgres://slipway:slipway@127.0.0.1:5432/slipway?sslmode=disable`. slipd applies database migrations when it starts;
`slipd migrate status|up|down [n]` manages them by hand.

`go test ./...` starts its own throwaway Postgres too, so it needs no setup. Set
`SLIPWAY_TEST_DATABASE_URL` to run the tests against a server of your own
instead; each test creates and drops its own database there.

The agent needs Docker 25 or later on the node (it uses the Unix socket, or
`DOCKER_HOST=tcp://...`). Set `SLIPWAY_DOCKER_TESTS=1` to also run the tests
that drive a real Docker daemon; with `SLIPWAY_BUILD_TEST_REPO` (this
repository's https URL) and `SLIPWAY_BUILD_TEST_COMMIT` (a pushed commit) they
also build with a real BuildKit.

To work on the dashboard, `cd web && pnpm install && pnpm dev` serves it on
port 5173 with live reload, proxying `/api` to slipd. `make web` builds it into
`internal/webui/dist`, which slipd embeds; a slipd built without it serves a
page saying to run `make web`.

The agent protocol is defined in [`proto/`](proto/slipway/agent/v1/agent.proto). After changing it,
run `make proto` and commit the regenerated code in `gen/`.

Run the checks CI runs:

```sh
gofmt -l . && go vet ./... && go test ./...
go tool -modfile=tools/go.mod buf lint
cd web && pnpm build
```

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md).

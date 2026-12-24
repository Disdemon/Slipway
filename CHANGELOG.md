# Changelog

Each release has a section here, which becomes its release notes: the release
workflow fails for a tag without one.

## Unreleased

## v0.2.0

A new dashboard, a marketplace of about 690 ready-made apps, and servers that
look after themselves. You can now do from the dashboard everything that used
to need a command.

Look around before you install: the
[live demo](https://disdemon.github.io/Slipway/demo/) is the real dashboard on
made-up apps, in your browser.

### Before you upgrade

Upgrade in **Settings → Updates** or with `slip upgrade latest`: first Slipway
itself, then your servers, one after another. Your apps and databases are not
restarted. These things change for what you already run:

- **Websites are away for some seconds, once on each server**, while its web
  server, Caddy, is replaced by a newer version.
- **Changes you save in the dashboard now wait** until you review and deploy
  them. Turn it off for an environment in the project's settings. `slip` and the
  API still deploy at once.
- **An app that stops answering is restarted** after a minute, and one that
  keeps crashing is paused for 5 minutes at a time. Turn it off in the app's
  settings or with `slip run --health-restart=false`. Databases are left alone.
- **From its next deploy, an app cannot take all the memory**: some is kept for
  the system and Slipway. It may have 4096 processes, and Docker keeps 30 MB of
  its output.
- **New alerts** go to channels that get every alert: an app ran out of memory,
  stopped answering, or fails more than 10% of its requests. A failed build now
  counts as a failed deploy.
- **Volume backups have a new format**, encrypted. The first one of each app
  sends everything again. The old ones stay and can still be restored. Turn on
  the backup of Slipway itself, or keep a copy of the passwords under an app's
  **More → Backups**: nothing else opens these backups.
- **Compose files** with a service of 0 replicas leave it out, where they ran
  one before, and those with `depends_on` conditions now wait for them.
- **An app with files can no longer be pinned to another server**, where it
  started with empty folders. Move it instead.

A server on the old version goes on working, but most of what is new needs its
agent upgraded too. Going back to v0.1.1 afterwards is not possible, as the
database changes; an upgrade that fails goes back by itself.

### The dashboard

- A new look: black and dark gray, or white, with teal only for what you can
  click. It opens faster, works on a phone, and can go on its home screen.
- **Home** says whether all is well or what needs attention, with your projects,
  servers and the latest activity.
- **The map** of a project is live: what each build is doing, how many visitors
  each app has, and what is wrong. Move, zoom and tidy it, and right-click an app
  for its logs, data or shell.
- **Create** is one search box: your repositories, every public repository on
  GitHub, databases, ready-made apps and Docker images. Press `C` to open it, or
  `?` for all shortcuts.
- **Deploy a repository with its address alone.** Slipway looks at it first and
  fills in the port, the variables, the database it asks for and a working
  address.
- **Review changes** shows each one, old and new, and which apps restart, then
  deploys them all at once.
- **Inbox** shows what happened while you were away.
- An app's page has one list of deployments, each with its build log and what it
  changed.
- **Traffic**: requests, failures, response times and the busiest pages, for an
  app or a whole project. **Logs** and **Metrics** of a whole project in one
  place.
- Variables, SQL, config files and Compose files have an editor with line
  numbers, undo and find.

### Marketplace

- About 690 ready-made apps, up from about 200, with a page for each that shows
  what it runs and what it keeps. Among them are Supabase, Penpot, Twenty,
  Chatwoot, Authentik, Odoo, Dify and ERPNext.
- Twenty are tested by Slipway every week. A test server starts each of the
  others every week, and the Marketplace says which ones start and why one did
  not.
- **Updates** for apps you deploy from now on: you see every change before it is
  made, and what you changed yourself stays.
- **Your own templates**: save a project and deploy it again in one step.
  Secrets are never saved.
- API keys and passwords you type for an app are kept as secrets. They were plain
  variables before; updating an app moves its keys too.

### Deploy and run

- **Automatic scaling** by CPU, by requests a minute, or both, between the fewest
  and the most replicas you allow.
- **Apps that sleep** when nobody visits and start again for the next visitor.
- **Apps that run once** per deploy, and apps that wait for others.
- **Several apps on one domain**: send a path such as `/api` to another app.
- **Move** an app or a database to another server with its files, or
  **duplicate** one.
- **Private images**: sign in once to GitHub, Docker Hub, GitLab or a registry of
  your own.
- **Deploy links** for other tools to call, and **Get the newest version** for an
  image such as `app:latest`.
- **Shared variables** for all apps of an environment, and **copying changes**
  from staging to production. Values of secrets are never copied.
- Reserve memory and CPU, and see what an app uses beside its limits.
- An app's own entrypoint and user, folders shared between apps, and the
  container settings that few apps need. Compose files keep all of these, where
  they gave a warning before.
- The first app you deploy from git sets up a server to build it.

### Data

- **File storage** for uploads and pictures, S3-compatible, beside the databases.
  An app connects in one click.
- **See and change your data**: tables, filters and SQL for Postgres, MySQL and
  MariaDB. MongoDB and Redis can be browsed.
- **Files** of an app: open, change, upload and download them in the browser.
- **Volume backups** send only what changed, with no size limit and no copy on
  the server's disk. They open with [restic](https://restic.net) too, without
  Slipway.

### Servers

- **A page for each server**: how busy it is, what runs there, and the updates of
  its system on Ubuntu and Debian, which an Admin installs or not.
- **Cloudflare**: apps and logs see the visitor's address, stored files are
  cleared after a deploy, and visitors can come in through a tunnel, so a server
  needs no open ports for them.
- Newer versions of what Slipway runs: Caddy 2.11.9, the image registry 3.1.5,
  BuildKit 0.35.2 and Railpack 0.46.2.

### Alerts and the API

- Alerts also go to Microsoft Teams, Google Chat, Mattermost, Rocket.Chat, ntfy,
  Gotify, Pushover and PagerDuty.
- The dashboard, `slip ps` and the AI diagnosis say why an app went down.
- **[API reference](https://disdemon.github.io/Slipway/api/)**:
  everything the dashboard does, you can do from a script. Your own Slipway has
  it as an OpenAPI file at `/api/v1/openapi.json`.

### Fixed

- Creating an app with the name of one that exists replaced that one.
- A copy of an environment, or a preview, kept addresses like
  `db.shop.internal` in its variables, and so reached the apps of the environment
  it was copied from.
- A Slipway update with a new version of Caddy took a server's websites down
  while it was downloaded, and for good if that failed.
- A Postgres database with version `18-alpine` stopped as soon as it started, and
  one could be changed from `17-alpine` to `18-alpine`, which its data does not
  survive.
- A new MongoDB database could, rarely, never take a write until it was
  restarted.
- A cron job that failed could go on showing as running.
- Some community apps were deployed only in part.
- A project's settings page was blank in the newest browsers.

## v0.1.1

Run an app from the dashboard without needing `slip` or a file: its storage,
domains, config files and limits are all there now.

Config files need the new agent: upgrade your servers after the dashboard. A
server that has not been upgraded refuses to deploy an app that has some, and
says so.

### New

- Keep folders of an app, open server ports, and set its health check, start
  command, and memory and CPU limits in the dashboard.
- Add, change and remove a service's domains in the dashboard, and change the
  image it runs.
- Config files: text files written into an app's container before it starts,
  from the dashboard, `slip run --file` or `files` in `slipway.toml`.
- Compose files from git bring the text files they mount, and `configs`, along
  as config files.
- A free address for services without a domain of their own, through sslip.io.
- Add a server from the dashboard: it gives you the command to run.
- The dashboard shows what to do first, and the setup page says where to find
  the setup code.
- The installer names the program or container that has port 80 or 443, and
  `--address IP` installs Slipway on one of the server's addresses only.
- Newer versions of the apps in several templates.

### Fixed

- DNS records through Cloudflare are now made for the server slipd itself runs
  on, when it has a public IPv4 address.
- Names and addresses fit on phones, and inputs with a set width, such as the
  pre-deploy command's, are drawn at the right size.
- A folder of a private repository, named where a file belongs, is no longer
  read as if its listing were the file.

## v0.1.0

The first release of Slipway: deploy apps, databases and preview environments
to servers you own.

Slipway is before 1.0. Things may still change between releases, and only the
latest release gets fixes.

### Deploy

- From a git push, a Dockerfile, Railpack or an image; Docker Compose files;
  `slipway.toml`, with `slip up` and `slip eject`.
- 20 one-click templates, and community catalogues.
- Health-gated deploys with rollback, pre-deploy commands, build variables and
  secrets, watch paths.
- GitHub, GitLab, Gitea, Forgejo and Bitbucket.
- Wait for CI, opt-in per service: a pushed commit is built and deployed only
  once every status and check the git host reports on it has succeeded.
  Manual deploys, rollbacks and redeploys do not wait.
- Replicas across servers, cron jobs, a shell into any container. A cron run
  waits while its service's latest deploy runs a pre-deploy command, then
  starts on the new image, or on the serving one if the command fails or takes
  too long.

### Environments and data

- Projects with environments and a preview per pull request.
- Variables, references and secrets, sealed in the database.
- Domains with automatic HTTPS, wildcard certificates.
- Redirects, basic auth and response headers for each domain, and a maintenance
  page you can switch on for a service.
- Postgres, MySQL, MariaDB, MongoDB and Redis, with S3 backups, restore
  drills and Postgres point-in-time recovery; volume backups.

### Operate

- Live and stored logs, request logs and drains; metrics; alerts to Discord,
  Slack, Telegram, email and webhooks.
- Built-in alert rules, CPU use among them, with thresholds and durations you
  can change for everyone; a project can override those of its services.
- Uptime checks and status pages; a project timeline.
- Self-upgrade that rolls back; control-plane backup and restore.

### Servers and teams

- A WireGuard mesh, a registry on each builder, image cleanup.
- Servers at Hetzner and DigitalOcean, DNS records at Cloudflare.
- Roles and project limits, single sign-on, passkeys, two-factor sign-in, a
  hash-chained audit log.
- AI diagnosis, reversible AI actions with approvals, and an MCP server.

### Security

- Releases are signed keylessly and come with SBOMs. The installer and
  self-upgrade check the signature before installing anything:
  [Verifying releases](https://disdemon.github.io/Slipway/operations/verifying-releases/).
- A [security policy](SECURITY.md) with private vulnerability reporting.

### Install

On a fresh Ubuntu 22.04 or 24.04, or Debian 12 server:

```sh
curl -fsSL https://raw.githubusercontent.com/Disdemon/Slipway/main/deploy/install.sh | sudo sh -s -- --domain slip.example.com --email you@example.com
```

See [Install](https://disdemon.github.io/Slipway/start/install/).

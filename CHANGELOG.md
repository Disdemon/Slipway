# Changelog

Each release has a section here, which becomes its release notes: the release
workflow fails for a tag without one.

## Unreleased

- A **live demo** on the website: the real dashboard on made-up apps, in your
  browser. Nothing to install, and nothing it does leaves the page.
- Home counts a service on every server that runs a copy of it, as the Servers
  page does.
- **File storage** for uploads and pictures, S3-compatible, beside the databases
  under **Create**. An app connects in one click, with the variables S3 libraries
  already read. It can have a domain for links that browsers open, and it is
  backed up like any volume. The first look at a repository offers it when the
  app asks for S3 settings.
- Volume backups send only what changed, encrypted, with no size limit and no
  copy on the server's disk (restic). With **stop during backup** the service is
  stopped only for what changed during a first pass. Servers still never hold
  your bucket's keys. Backups made before stay as they are, and a server keeps
  making whole archives until its agent is upgraded. Admins can copy the
  password that opens a service's backups with restic, without Slipway. When
  Slipway backs itself up, it does so right after a new password is made.
- Going back to a page shows it at once, and then brings it up to date.
- Config files, SQL, Compose files and variables are written in an editor with
  line numbers, colours, undo and find.
- Long logs stay quick, and the live log of a project keeps 20,000 lines.
- A new look: black and dark gray (or white) with teal only for buttons, links
  and what is selected, its own font, and the logos of what each app runs.
- The project page is a map you can move, zoom and tidy, and a list on phones.
- An app's page has one list of deployments, each with its build log, pre-deploy
  output and changes, in place of separate lists of builds and deploys. Shell,
  cron jobs, backups and diagnosis are under **More**, and its settings have a
  list to jump around with.
- Settings are in sections with addresses of their own, such as
  `/settings#backups`.
- Fixed: a project's settings page was blank in the newest browsers.
- Fixed: a new MongoDB database could, rarely, never take a write until it was
  restarted.
- Fixed: a Postgres database with version `18-alpine` stopped as soon as it
  started, and one could be changed from `17-alpine` to `18-alpine`, which its
  data does not survive.
- Fixed: a slow change to a MySQL database from the **Data** tab, and rarely a
  slow query, went on in the database after the 15 second limit.
- Fixed: a Compose file with an empty `entrypoint` kept the image's own, so its
  `command` went to the wrong program.
- Logs are live as soon as you open them, with times in your own timezone,
  errors and warnings marked, and search as you type.
- Look into a database from the dashboard: a **Data** tab with its tables, rows
  you can filter, sort, add, change and delete, and a place to write SQL, which
  only reads until you allow changes. MongoDB and Redis can be browsed.
- Look at an app's files from the dashboard: a **Files** tab under **More** to
  open folders, change a text file, upload, download, rename and delete. It
  says which files stay when you deploy and which do not. The app must be
  running, and its image needs a shell.
- **Logs** and **Metrics** of a whole project: every service's lines in one
  list, live or searched, and what each service uses, side by side.
- The dashboard opens faster: it loads 247 kB of files instead of about 1.2 MB,
  and the other pages after that.
- Menus and tabs work with the arrow keys, and a click beside a dialog no
  longer throws away what you typed in it.
- Newer versions of what Slipway runs on your servers: Caddy 2.11.9, the image
  registry 3.1.5, BuildKit 0.35.2 and Railpack 0.46.2.
- Fixed: when a Slipway update came with a new version of Caddy, the websites on
  a server were down while it was downloaded, and stayed down if the download
  failed. The old one now runs until the new one is there.
- Domains behind Cloudflare: logs and apps see the visitor's address instead of
  Cloudflare's, stored files are cleared after each deploy, and a switch keeps
  Cloudflare from storing any.
- Let visitors in through a Cloudflare tunnel, with one click on a server's page:
  the server then needs no open ports for them and can stand behind a home
  router.
- The map shows what each service uses right now, and a right click on one opens
  its logs, data or shell, or redeploys it. Press `?` for keyboard shortcuts.
- **Connect** on an app's Variables tab adds the variable it needs to reach a
  database or another app. Typing `${` in a value lists everything else you
  can refer to.
- **Create** is one search box: your own repositories, every public repository
  on GitHub, databases, ready-made apps and Docker images. Press `C` in a
  project to open it. Picking an image offers its versions.
- **More than 100 more ready-made apps**, about 690 in all, among them Supabase,
  Penpot, Twenty, Chatwoot, Authentik, Odoo, Rocket.Chat, Dify and ERPNext.
- **Apps that run once.** An app can do its work once per deploy and stop, such
  as filling a database, with a time limit and another try when it fails. In its
  settings under **How it runs**, with `slip run --once`, or `run_once` in
  `slipway.toml`.
- **Apps that wait.** A deploy can wait until other apps are deployed and
  healthy, or have finished: **Wait for other apps** in its settings,
  `--wait-for`, or `wait_for`. The old version runs on until then. Compose files
  with `depends_on` conditions now work this way instead of giving a warning.
  Servers need the new agent for both.
- **Several apps on one domain.** Send a path such as `/api` to another app, or
  to another port of the same one: under an app's **Domains**, or with `paths`
  in `slipway.toml`. Saving applies at once, without a deploy. The map shows who
  answers where. Compose files with `PathPrefix` rules now work this way; before,
  such an app took the whole domain. Servers need the new agent.
- A service that a Compose file gives 0 replicas is left out. It ran one before.
- **Container settings.** The few apps that need them can have a folder to start
  in, a host name, extra names, limits such as open files, and fewer rights. They
  are in an app's settings and in `slipway.toml`, and Compose files that say
  `working_dir`, `hostname`, `extra_hosts`, `ulimits`, `cap_drop` or
  `no-new-privileges` keep them, where they were left out with a warning.
  Servers need the new agent.
- **Apps can share files.** Keep a folder and choose another app's, or name the
  same volume in a Compose file. They run on the same server, and a restore
  stops all of them. A Compose file used to give a warning instead.
- An app can have its own entrypoint and user: in its settings, with
  `--entrypoint` and `--user`, in `slipway.toml`, and from Compose files. Its
  server needs the new agent; an older one refuses the deploy and says so.
- **The map is live.** A card shows what its build is doing (`npm ci`, step 4
  of 7, 1:12), and an app's visitors flow in above it: requests a minute, in
  red when some fail. Text is larger and clearer everywhere.
- The map says at its top what is wrong, also when an app runs but fails its
  visitors.
- **On a phone**, a project starts with what is wrong, with buttons for the logs
  and a restart, every service has its actions, and the dashboard can go on your home screen.
- **A page for each server.** How busy it is, its load over time, what runs
  there, and updates of its system: Slipway looks for them once a day on Ubuntu
  and Debian, and an Admin installs them, only the security fixes if wanted, or
  restarts the server, from the dashboard or with `slip nodes updates` and
  `slip nodes restart`. Docker's own updates, which restart every app, are left
  out unless you ask for them. The Servers page is now a list to compare them
  by.
- **A home page.** The first page says whether all is well or what needs
  attention, with a link to where to fix it. Below it are your projects with
  their visitors, the latest activity of all of them, your servers, and what is
  still worth setting up. `G` then `H` opens it.
- **Automatic scaling.** An app gets more replicas when it is busy and fewer when
  it is quiet, between the fewest and the most you allow. It goes by CPU, by
  requests a minute, or both. New ones start only on servers with room, and one
  that leaves gets no new visitors before it stops. The app's settings show how
  busy each is and what keeps it from having more. It is under **Replicas**, in
  `slip scale --min 2 --max 6`, and `autoscale` in `slipway.toml`.
- **Traffic.** An app's Metrics tab now starts with its visitors: how many
  requests, how many failed, how fast they were, and which pages are busiest,
  slowest or failing. Click a page to see its requests. A project's Metrics page
  has them for all its apps. `slip metrics` shows them too.
- Alerts also go to **Microsoft Teams, Google Chat, Mattermost, Rocket.Chat,
  ntfy, Gotify, Pushover and PagerDuty**. PagerDuty gets an incident that closes
  when the alert is over.
- A new alert, **Many requests fail**, fires when more than 10% of an app's
  requests end in a server error over 5 minutes. It is on by default. Upgrade
  your servers to start counting.
- **Marketplace.** About 690 ready-made apps, up from about 200, with their
  logos, categories and a search that knows what an app is for. Each has a page
  that shows what it runs, how its parts connect and what it keeps, and deploys
  into a new project or one you have. Twenty are tested by Slipway every week.
  A test server starts each of the others every week too, and the Marketplace
  says which ones start and why one did not.
- API keys and passwords you type for a community app are kept as secrets. They
  were plain variables, which everyone in the project could read. LibreChat now
  asks for the key it needs, and Healthchecks makes its own.
  Updating an app that you deployed earlier moves its keys too.
- **Your own templates.** Save a project as a template from its **Create** menu,
  and deploy it again in one step. Domains are asked for, secrets are made anew
  or asked for and never saved, and saving it again offers the change to what
  you deployed from it. In the terminal it is `slip templates save`.
- **Updates for Marketplace apps.** When a newer version of an app you deploy
  from now on is out, the project says so. You see every change before it is
  made, and what you changed yourself stays. In the terminal it is
  `slip templates update`.
- Fixed: a cron job that failed could go on showing as running, when another
  job on the server changed at the same moment.
- Fixed: some community apps deployed only in part, because their app and its
  database waited for each other, or because a folder's path ended in a slash.
  A Compose file of your own with such a path works now too.
- **API reference.** Everything the dashboard does, you can do from a script. The
  website lists every route with what it takes and gives, and your own Slipway
  has it as an OpenAPI file at `/api/v1/openapi.json`.
- **Private images.** Sign in once to GitHub, Docker Hub, GitLab or a registry
  of your own, in Settings → Registries or with `slip registry login`. Every
  server then pulls private images by itself, and builds can start from them.
  Upgrade your servers first: an older agent pulls only public images.
- **Shared variables**: set a value once for an environment and use it in any of
  its services as `${{shared.NAME}}`. Changing one deploys the services that use
  it. They are in the project's settings, and `slip env shared`.
- **Review changes before they deploy.** Settings and variables you save in the
  dashboard now wait. A bar says how many there are, and **Review and deploy**
  shows each one, old and new, and which services restart, then deploys them all
  at once, each service only once. Turn it off per environment in the project's
  settings to deploy as you save, as before. `slip` and the API still deploy at
  once; `slip changes` shows, deploys or discards what waits.
- **Copy changes between environments.** See what staging has that production
  does not, pick what to take along, and review it there before it deploys. New
  services come too. Values of secrets are never copied: you are asked for the
  ones that are missing. Under the environment's name in a project, and as
  `slip changes compare` and `slip changes copy`.
- Fixed: a copy of an environment, or a preview, kept addresses like
  `db.shop.internal` in its variables, and so reached the services of the
  environment it was copied from.
- **Duplicate** a service: a new one with the same settings, variables and
  secrets, but none of the data. `slip duplicate web web2` does the same.
- The first app you deploy from git sets up a server to build it. Before, the
  dashboard told you to run a command. Change it on the Servers page.
- Turn pull request previews on and off, and change them, in a project's
  settings.
- Delete a project together with its services, after typing its name, or with
  `slip projects rm --services N`. The files and database contents stay on the
  servers.
- One app can no longer take its server down: some memory is kept for the
  system and Slipway, Docker's log files are limited to 30 MB for each
  container, and an app may have 4096 processes. It applies to each app from
  its next deploy.
- One app that wants all the memory no longer slows down the others on its
  server: it runs out a little before they would. This applies from its next
  deploy too.
- Apps recover by themselves. Slipway keeps checking the page of a running app
  and restarts it after a minute without an answer, and pauses one that keeps
  crashing for 5 minutes at a time. Turn this off for an app in its settings,
  with `slip run --health-restart=false`, or with `restart = false` in
  `slipway.toml`. Databases are never restarted by it.
- The dashboard, `slip ps` and the AI diagnosis say when an app ran out of
  memory, crashed or stopped answering, with two new alerts: `out_of_memory`
  and `not_answering`.
- An app's settings show what it uses next to its limits, and suggest a memory
  limit after about a day.
- Reserve memory and CPU for an app: in its settings, with `slip run
  --reserve-memory` and `--reserve-cpus`, in `slipway.toml`, or from a Compose
  file's `reservations`. Upgrade your servers first: an older agent refuses to
  deploy an app that reserves some.
- The Servers page shows each server's memory, which services use most of it,
  and a warning when more is reserved than there is.
- Move an app or a database to another server with its files, in its settings
  or with `slip move`. It is offline while the files are copied. If anything
  goes wrong it starts again where it was. Upgrade both servers first.
- Pinning an app that has files to another server is now refused. It used to
  start there with empty folders; use `slip move`.
- **Deploy links**: an address that deploys one service when another tool calls
  it, such as the one that builds it. For an image it gets the newest version of
  the tag, or another tag with `?tag=`; for code, the newest commit. Make one in
  the service's settings or with `slip deploy-link`.
- **Get the newest version** of an image such as `app:latest`, in the service's
  menu or with `slip redeploy --newest`. Slipway then knows exactly which version
  runs: every replica runs the same one, and a rollback brings the old one back.
- **Deploy a repository with its address alone.** Slipway looks at it first and
  fills in the branch, the port its Dockerfile names and the variables in its
  `.env.example` or Compose file. It makes the database it asks for, makes up its secrets, and
  gives it a working address. An image's port is filled in too.
- Fixed: creating an app with the name of one that exists replaced that one.
- **Inbox**: a button next to the logo shows what happened while you were away:
  alerts, fixes waiting for your approval and new versions of Slipway. Everyone
  has their own, with what they have not read yet marked.
- **Apps that sleep.** An app nobody visits can stop after 5 minutes to 7 days,
  use no memory or CPU, and start again for its next visitor, who waits
  meanwhile. Off unless you turn it on: in the app's **Domains** tab, for all
  previews of a project, with `slip service sleep --after 15m`, or with
  `sleep_after` in `slipway.toml`. Upgrade your servers first.
- A failed build now raises the "Deploy failed" alert, so it reaches your
  channels too. Until now only a failed deploy did.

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

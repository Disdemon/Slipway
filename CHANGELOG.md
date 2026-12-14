# Changelog

Each release has a section here, which becomes its release notes: the release
workflow fails for a tag without one.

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
- Replicas across servers, cron jobs, a shell into any container.

### Environments and data

- Projects with environments and a preview per pull request.
- Variables, references and secrets, sealed in the database.
- Domains with automatic HTTPS, wildcard certificates.
- Postgres, MySQL, MariaDB, MongoDB and Redis, with S3 backups, restore
  drills and Postgres point-in-time recovery; volume backups.

### Operate

- Live and stored logs, request logs and drains; metrics; alerts to Discord,
  Slack, email and webhooks.
- Uptime checks and status pages; a project timeline.
- Self-upgrade that rolls back; control-plane backup and restore.

<!-- TODO(release): before tagging, add a line for each of these that has
merged, then delete this comment. The release workflow refuses to build a tag
while it is here.
- #66 cron hold
- #67 Telegram alerts and tunable thresholds
- #68 deploys that wait for CI
- #69 domain rules and maintenance mode
-->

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

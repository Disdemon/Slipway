# Architecture decision records

Each significant design decision gets a short record here: the context, what
we decided, and what it costs us. Records are numbered and never rewritten; a
later record supersedes an earlier one instead.

| # | Decision | Status |
|---|----------|--------|
| [001](0001-no-orchestrator-in-core.md) | No Swarm, no Kubernetes in the core | Accepted |
| [002](0002-agent-enrollment-and-desired-state.md) | Agent enrollment and the desired-state stream | Accepted |
| [003](0003-running-workloads-with-docker.md) | Running workloads with the Docker Engine API | Accepted |
| [004](0004-postgres-state-projects-and-placement.md) | Postgres state, projects and placement | Accepted |
| [005](0005-edge-proxy-and-tls.md) | Edge proxy, domains and automatic HTTPS | Accepted |
| [006](0006-health-gated-deploys-and-rollback.md) | Health-gated deploys and rollback | Accepted |
| [007](0007-builds-from-git.md) | Builds from git | Accepted |
| [008](0008-control-center-auth-and-events.md) | Control Center, sign-in and live events | Accepted |
| [009](0009-preview-environments.md) | Preview environments | Accepted |
| [010](0010-environments-and-variables.md) | Environments, variable references and secrets | Accepted |
| [011](0011-github-app.md) | Connecting GitHub through a GitHub App | Accepted |
| [012](0012-databases.md) | Databases and backups | Accepted |
| [013](0013-ai-diagnosis.md) | Read-only AI diagnosis | Accepted |
| [014](0014-observability.md) | Metrics, log search and alerts | Accepted |
| [015](0015-install.md) | Install and first run | Accepted |
| [016](0016-mesh.md) | Server mesh and internal names | Accepted |
| [017](0017-registry.md) | Built-in image registry | Accepted |
| [018](0018-zero-config-builds.md) | Zero-config builds with Railpack | Accepted |
| [019](0019-compose.md) | Docker Compose files as stacks | Accepted |
| [020](0020-dokforge-toml.md) | dokforge.toml, dok up and dok eject | Accepted |
| [021](0021-templates.md) | Maintained templates | Accepted |
| [022](0022-totp.md) | Two-factor sign-in | Accepted |
| [023](0023-slack-and-email-alerts.md) | Slack and email alerts | Accepted |
| [024](0024-palette-actions.md) | Actions in the ⌘K palette | Accepted |
| [025](0025-image-cleanup.md) | Cleaning up old images on servers | Accepted |
| [026](0026-mongodb-and-mariadb.md) | MongoDB and MariaDB | Accepted |
| [027](0027-secrets-at-rest.md) | Secrets at rest | Accepted |
| [028](0028-audit-log.md) | Audit log | Accepted |
| [029](0029-self-upgrade.md) | Safe self-upgrade | Accepted |
| [030](0030-control-plane-backup.md) | Control-plane backup | Accepted |
| [031](0031-teams-and-roles.md) | Teams and roles | Accepted |
| [032](0032-container-shell.md) | Container shell | Accepted |
| [033](0033-cron-jobs.md) | Cron jobs | Accepted |
| [034](0034-replicas.md) | Replicas | Accepted |
| [035](0035-git-hosts.md) | GitLab, Gitea, Forgejo and Bitbucket | Accepted |
| [036](0036-public-databases.md) | Public database access | Accepted |
| [037](0037-volume-backups.md) | Volume backups | Accepted |
| [038](0038-community-templates.md) | Community templates | Accepted |
| [039](0039-ai-actions.md) | AI actions: plans, policies and undo | Accepted |
| [040](0040-mcp-server.md) | MCP server: agent tools, plans and scoped tokens | Accepted |
| [041](0041-uptime.md) | Uptime checks from outside, probes and status pages | Accepted |
| [042](0042-restore-drills-and-pitr.md) | Restore drills and Postgres point-in-time recovery | Accepted |
| [043](0043-project-timeline.md) | The project timeline and chart markers | Accepted |
| [044](0044-cloud-servers-dns-and-wildcards.md) | Cloud servers, DNS records and wildcard certificates | Accepted |
| [045](0045-sso-and-passkeys.md) | Single sign-on and passkeys | Accepted |
| [046](0046-website.md) | The website, the demo recording and the five-minute measurement | Accepted |
| [047](0047-look.md) | DokForge's look: black, gray and white, in dark and light | Accepted |
| [048](0048-pre-deploy-command.md) | Pre-deploy commands | Accepted |
| [049](0049-build-variables.md) | Build variables and build secrets | Accepted |
| [050](0050-watch-paths.md) | Watch paths and skip markers | Accepted |
| [051](0051-stored-logs.md) | Stored logs, request logs and log drains | Accepted |
| [052](0052-wait-for-ci.md) | Deploy a pushed commit only once its CI passed | Accepted |
| [053](0053-domain-rules-and-maintenance.md) | Per-domain rules and maintenance mode | Accepted |
| [054](0054-telegram-and-alert-thresholds.md) | Telegram alerts and tunable thresholds | Accepted |
| [055](0055-signed-releases.md) | Signed releases | Accepted |
| [056](0056-config-files.md) | Config files | Accepted |
| [057](0057-protecting-the-server.md) | Protecting the server from its apps | Accepted |
| [058](0058-recovery.md) | Recovering running apps, and saying what happened | Accepted |
| [059](0059-sensible-limits.md) | Limits next to real use, and reserved memory and CPU | Accepted |
| [060](0060-moving-a-service.md) | Moving a service to another server with its files | Accepted |
| [061](0061-database-data.md) | Seeing and changing what is in a database | Accepted |
| [062](0062-project-observability.md) | Logs and metrics of a whole project | Accepted |
| [063](0063-shared-variables.md) | Shared variables, and duplicating a service | Accepted |
| [064](0064-create-search.md) | One search for everything a project can run | Accepted |
| [065](0065-reviewing-changes.md) | Reviewing changes before they are deployed | Accepted |
| [066](0066-copying-changes.md) | Copying changes between environments | Accepted |
| [067](0067-deploy-links.md) | Links that deploy a service | Accepted |
| [068](0068-inbox.md) | An inbox for each member | Accepted |
| [069](0069-file-browser.md) | Looking at and changing an app's files | Accepted |
| [070](0070-sleeping-apps.md) | Apps that sleep while nobody visits | Accepted |
| [071](0071-registry-sign-ins.md) | Sign-ins for private images | Accepted |
| [072](0072-marketplace.md) | The marketplace | Accepted |
| [073](0073-traffic.md) | Traffic of each service | Accepted |
| [074](0074-home-page.md) | A home page | Accepted |
| [075](0075-server-updates.md) | Updates of a server's system | Accepted |
| [076](0076-readable-and-alive.md) | A readable dashboard and a live map | Accepted |
| [077](0077-entrypoint-user-and-shared-volumes.md) | Entrypoint, user and shared volumes | Accepted |
| [078](0078-services-that-run-once.md) | Services that run once, and deploys that wait | Accepted |
| [079](0079-domains-with-paths.md) | Domains with paths | Accepted |
| [080](0080-container-settings.md) | Container settings, and keys signed with others | Accepted |
| [081](0081-catalogue-checks.md) | Trying the community apps | Accepted |
| [082](0082-more-alert-channels.md) | More alert channels | Accepted |
| [083](0083-app-updates.md) | Updating apps from the Marketplace | Accepted |
| [084](0084-own-templates.md) | Your own templates | Accepted |
| [085](0085-api-reference.md) | API reference | Accepted |
| [086](0086-automatic-scaling.md) | Automatic scaling | Accepted |
| [087](0087-cloudflare.md) | Cloudflare: visitors' addresses, the cache and a tunnel | Accepted |
| [088](0088-ready-made-parts.md) | Ready-made parts first, and kept up to date | Accepted |
| [089](0089-first-ten-minutes.md) | Look before asking: deploying a repository from its address alone | Accepted |
| [090](0090-restic-volume-backups.md) | Volume backups with restic | Accepted |
| [091](0091-dashboard-parts.md) | The dashboard's menus, tabs and dialogs are Base UI's | Accepted |
| [092](0092-file-storage.md) | File storage that connects like a database | Accepted |
| [093](0093-live-demo.md) | The live demo is the dashboard on made-up data | Accepted |
| [094](0094-whole-screen.md) | Pages fill the window, and an open app sits beside the map | Accepted |
| [095](0095-themes.md) | Themes, an accent, text size and a clock of your own | Accepted |
| [096](0096-name-and-logo.md) | A team's own name and logo | Accepted |
| [097](0097-home-panels.md) | Home is arranged by who looks at it | Accepted |
| [098](0098-views-and-projects.md) | Map, cards or list, several apps at once, and projects of one's own | Accepted |
| [099](0099-everything.md) | One page with everything, and filters that are kept | Accepted |
| [100](0100-database-overview.md) | A database opens on how it is doing | Accepted |
| [101](0101-readable-logs.md) | Logs one can read | Accepted |
| [102](0102-traffic-between-apps.md) | Traffic between apps, counted in the kernel | Accepted |
| [103](0103-ask-or-change.md) | Ask or change, in the search box | Accepted |
| [104](0104-moving-in.md) | Moving in from another platform | Accepted |
| [105](0105-branch-and-image-previews.md) | Previews of a branch or an image | Accepted |
| [106](0106-ai-tools-sign-in.md) | AI tools sign in with your account | Accepted |
| [107](0107-image-scanning.md) | Scan images for known holes | Accepted |
| [108](0108-outside-secret-stores.md) | Outside secret stores, Infisical first | Accepted |
| [109](0109-database-failover.md) | A second copy of a Postgres database, with Patroni | Accepted |
| [110](0110-app-overview.md) | An app opens on how it is doing | Accepted |
| [111](0111-metadata-and-registry-writes.md) | Apps do not reach the cloud's metadata, and only a builder writes to its registry | Accepted |
| [112](0112-every-browser-and-everyone.md) | Every screen is checked for everyone, in three browser engines | Accepted |
| [113](0113-update-messages.md) | The alert channels tell of a new version of DokForge | Accepted |
| [114](0114-moving-in-from-railway.md) | Moving in from Railway | Accepted |
| [115](0115-on-your-phone.md) | DokForge on your phone | Accepted |
| [116](0116-stop-first-services.md) | A service can ask that two versions of it never run at once | Accepted |
| [117](0117-backups-in-parts.md) | Large backups go to the bucket in parts | Accepted |
| [118](0118-code-fixes.md) | Fixes of the code, as pull requests | Accepted |
| [119](0119-database-care.md) | Looking after a database | Accepted |
| [120](0120-beside-another-platform.md) | Beside another platform | Accepted |
| [121](0121-sites-without-a-container.md) | Websites of files only need no container | Accepted |
| [122](0122-following-a-request.md) | Following one request through all apps | Accepted |
| [123](0123-templates-between-releases.md) | New versions of templates between releases | Accepted |
| [124](0124-removing-the-other-platform.md) | Removing the other platform | Accepted |
| [125](0125-hardening-the-panel.md) | Hardening the panel | Accepted |
| [126](0126-servers-that-restart-run-long-or-run-busy.md) | Servers that restart, run long, or run busy | Accepted |
| [127](0127-backups-of-every-database.md) | Backups of every database on a server | Accepted |
| [128](0128-ending-builds.md) | Ending builds that do not end | Accepted |
| [129](0129-upgrades-that-survive-a-reboot.md) | Upgrades that survive a reboot | Accepted |
| [130](0130-alerts-that-arrive.md) | Alerts that arrive | Accepted |
| [131](0131-data-outlives-what-it-was-made-for.md) | Data outlives what it was made for | Accepted |
| [132](0132-changing-one-thing.md) | Changing one thing leaves the rest | Accepted |
| [133](0133-the-dashboards-own-address.md) | The dashboard's own address | Accepted |
| [134](0134-a-restart-restarts.md) | A restart starts new containers | Accepted |
| [135](0135-pushes-in-order.md) | Pushes take turns, and builds outlive a restart | Accepted |
| [136](0136-folders-become-volumes.md) | An app's own folders on the server become volumes | Accepted |
| [137](0137-moving-an-app-over.md) | Moving an app over with one press | Accepted |
| [138](0138-dokforge.md) | The name DokForge | Accepted |

## Template

```markdown
# ADR-NNN: Title

- **Status:** Proposed | Accepted | Superseded by ADR-NNN
- **Date:** YYYY-MM-DD

## Context
## Decision
## Consequences
## Alternatives considered
```

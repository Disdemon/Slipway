# ADR-088: Ready-made parts first, and kept up to date

- **Status:** Accepted
- **Date:** 2026-12-24

## Context

DokForge stands on Docker, Caddy, BuildKit, Railpack, WireGuard and
cloudflared. Around them, more and more was written by hand, also where a
mature part exists: the dashboard's menus and dialogs, its data loading, and
the backups of volumes. And the parts it does stand on were pinned once and
then forgotten: Renovate watched only the templates, so Caddy was a minor
version and nine releases behind.

Moving Caddy to a newer version also showed a fault. The agent removed the
running proxy, then pulled the new image, then started it. Every website on
the server was down for the length of a download, and for good if the registry
refused it.

## Decision

### Ready-made first

Before a part is written, the ready-made ones are looked at: licence, how alive
it is, its memory on a server with 2 GB, and whether it is one more service to
run. Our own is right when it is small glue, or when the alternative brings its
own screens or services. It is not right for something many people already
maintain.

| Part | Decision |
|---|---|
| Menus, tabs, dialogs, data loading, editors, long lists in the dashboard | Libraries, in DokForge's look |
| Volume backups | restic, if servers need not hold the storage's keys |
| Object storage | An existing server, offered like a database |
| A standby for a database | Patroni, if it is asked for; never our own |
| Changing people's code | An existing agent, with their key; never our own |
| Running containers, the mesh, metrics, logs, uptime checks | Ours |

### Kept up to date

`renovate.json` watches, besides the templates:

- the images the agent runs, pinned in Go, and Railpack: once a week, in one
  pull request;
- Go libraries, the dashboard's and site's libraries, and CI's actions: once a
  month, one pull request each.

A test fails when a pinned image is one Renovate does not watch. Railpack's
checksums are changed by hand, and builds refuse the download until they are.

### A new version replaces a running one only once it is here

The edge proxy, the tunnel and the registry keep running until their
successor's image is on the server. The proxy's is pulled in the background, so
deploys do not wait for it. If it cannot be had, the older proxy goes on, takes
new routes, says why in the server's status, and the agent tries again after a
minute.

## Consequences

- An update of the proxy still closes its ports for the moment between one
  container and the next: both want ports 80 and 443.
- A server can run an older proxy than its agent expects for a while. The
  configuration must therefore work with the version before too.

## Alternatives considered

- **Updating without pinning** (`caddy:2`): a server would change version on
  its own, untested, whenever the image is pulled.
- **Two proxies side by side during an update** with shared ports: Docker
  publishes a port to one container only.

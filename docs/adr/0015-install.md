# ADR-015: Install and first run

**Status:** Accepted

## Context

Until now Slipway ran only from a checkout: `slipd --dev-postgres` and a
hand-run `slip-agent join`. Dokploy and Easypanel both install with one
command on a fresh server and end with a dashboard URL, and that first ten
minutes decides whether people keep going. We want the same, without giving
up what makes Slipway different: plain binaries, no orchestrator, and
agents that keep apps running when the control plane is down.

## Decision

**One script, `deploy/install.sh`, for Ubuntu 22.04/24.04 and Debian 12 on
amd64 and arm64.** `curl -fsSL …/install.sh | sudo sh -s -- --domain NAME`
installs the control plane on the first server and joins that same server
as a node, so it runs apps too. `… | sudo sh -s -- join --server H:7443
--token T` adds another server; `slip token create` prints that line.
Running the script again upgrades: it replaces the binaries and restarts the
services, keeping `/etc/slipway` and all data. Other systems are refused
unless `SLIPWAY_ANY_OS=1` is set, so a failure on one we never tried is not
mistaken for a bug.

**Binaries come from GitHub Releases.** Pushing a `v*` tag runs
`.github/workflows/release.yml`, which builds static binaries
(`CGO_ENABLED=0`) of slipd, slip-agent and slip for linux amd64/arm64, slip
for macOS and Windows, and a `SHA256SUMS`. The script downloads from
`releases/latest` or `--version vX.Y.Z` and refuses a binary whose checksum
does not match. `--binaries DIR` installs from a folder instead, for tests.
The checksums come from the same place as the binaries, so they catch a
broken download, not a compromised release; signing releases is later work.

**slipd and slip-agent run under systemd; Postgres runs in a container.**
The binaries are self-contained, so a unit file is the simplest supervisor
and `journalctl -u slipd` is where people already look. slipd's state is in
Postgres (ADR-002); the installer runs `postgres:17` as `slipway-postgres`
with a named volume, published only on `127.0.0.1:5439`, with a random
password in `/etc/slipway/` (0600). Docker is installed from Docker's own
apt repository when missing, because the agent needs it anyway.

**The dashboard is served by the node's own edge proxy.** The control plane's
server already runs Caddy for apps (ADR-005), with ports 80 and 443 and
automatic certificates. Rather than a second web server, slipd also listens
on a Unix socket (`--socket`, `/var/lib/slipd/run/slipd.sock`, 0600), and the
agent on that server is told the dashboard's domain
(`--dashboard-domain`). It mounts the socket's directory into the proxy
container, at `/run/slipd`, and adds a route from the domain to the socket.
Only the proxy has the mount: app containers cannot reach slipd this way.
The route comes before every app route, and slipd refuses a service domain
equal to its public URL's host, so an app cannot take over the dashboard.

Requests on the socket all come from Caddy, so slipd takes the client's
address there from the rightmost `X-Forwarded-For` entry, which Caddy sets
itself. Without this every visitor would share one sign-in rate limit. The
TCP listener on `127.0.0.1:7070` stays as it was, for the installer's
health check and for local tools, and never trusts that header.

GitHub webhooks are served on the main address too, so the public URL
(`--public-url https://NAME`) is all a GitHub repository or app needs.

**No domain? Use the IP.** Without `--domain`, the dashboard is at
`<ip-with-dashes>.sslip.io`, which resolves to the server's address, so
HTTPS works on first run. The script stops if the address is private, since
Let's Encrypt could not reach it.

**First run.** slipd writes its setup code to `/var/lib/slipd/setup-code`
(0600) while no account exists and removes it once the owner account is
made. The script prints the dashboard URL and that code. To join the local
agent before any account exists, the script runs `slipd admin join-token`,
which reads the database and CA directly and prints a one-use, one-hour
token, as `slipd admin create` does for accounts.

The script also opens 80, 443 (TCP and UDP) and 7443 in ufw when ufw is
active, and stops before changing anything if another program holds those
ports. It names the program, or the container.

**`--address IP[,IP]` leaves the other addresses alone** (added December
2026). By default the edge proxy takes 80 and 443 on every address, and Linux
refuses that when anything has the port on even one of them, a loopback
address included. With `--address`, the proxy container publishes its ports on
those addresses only (`SLIP_AGENT_EDGE_ADDRESS` in
`/etc/slipway/slip-agent.env`), so Slipway can share a server that has a
second address with another web server. CI needs it too: some GitHub runners
hold `127.0.0.2:443` themselves. The addresses must exist when Docker starts
the container.

## Consequences

- A fresh server goes from nothing to a dashboard over HTTPS with one
  command, and adding a server is one more.
- CI runs the real installer on a fresh Ubuntu runner on every pull request
  (`deploy/test-install.sh`): it makes the owner account with the setup code
  through the edge proxy, deploys nginx at a domain, checks that the
  dashboard's domain is refused for a service, and upgrades.
- If the agent on the control plane's server is down, its proxy keeps
  serving the dashboard, but a changed dashboard domain waits for it. The
  domain lives in `/etc/slipway/slip-agent.env`; changing it means editing
  that file and `slipd.env` together.
- Postgres in a container is upgraded by hand (dump and restore) across
  major versions. Backups of slipd's own database are later work.
- RHEL-family systems, Alpine and macOS servers are not supported yet.

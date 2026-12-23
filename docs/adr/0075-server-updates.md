# ADR-075: Updates of a server's system

- **Status:** Accepted
- **Date:** 2026-12-23

## Context

Slipway kept apps and itself up to date, and left the server below them to
SSH. Nobody was told that a server had security updates waiting, or that an
installed kernel needed a restart. The Servers page also showed everything
about every server at once, in cards that grew with each feature.

## Decision

**Each server has a page**, at `/servers/{id}`: its load now and over time,
what runs on it, its system's updates and its settings. The Servers page
becomes a list to compare them by.

**The agent looks once a day** (`internal/sysupdate`), on Debian and Ubuntu,
which is where Slipway installs. It runs `apt-get update`, then simulates an
upgrade and reports each package, whether it comes from a security archive,
and whether it is one of Docker's. It also reports the system's name, its
kernel, when it started, whether it installs security updates by itself, and
whether it needs a restart: it says so in `/run/reboot-required`, or a newer
kernel is installed than the one that runs.

**Slipway installs nothing by itself.** An Admin does, from the dashboard or
with `slip nodes updates --install`; it is in the audit log. What is installed
is what the last look found, by name:

- All of it, or only the security fixes.
- **Docker's packages only if asked for**, as updating them restarts every
  container. The installation is simulated first, and stops if another package
  would bring in a newer Docker.
- With `--no-remove`, so that apt fails rather than remove a package, and
  keeping settings files that were changed.
- Without needrestart, which could restart Docker. Programs that were running
  keep their old code until they restart, and the page says so.

**It runs in a systemd unit of its own** (`slipway-system-updates`), started
with `systemd-run`, so it goes on when the agent restarts or is updated. Its
result is in a file, which the agent reads and reports, with the end of apt's
output. If the server went down in the middle of it, the agent says that it was
interrupted; the next installation first finishes what was left half done
(`dpkg --configure -a`).

**A restart** (`systemctl reboot`) is refused while updates are being
installed, and while a build, a backup, a restore or a move runs there.

Agents that predate this report no system, and the page says to update them.

## Consequences

- slipd can now make a server install packages and restart. Both are for
  Admins. The agent already ran as root and controls Docker, so slipd could do
  as much before; package names are checked by the agent before they reach
  apt's command line, and slipd cannot choose them.
- A restart takes the apps on the server down until it is back. Nothing is
  moved away first; replicas on other servers keep answering. The offline alert
  can fire if it takes longer than its rule allows.
- Other systems, such as Fedora, show their name and kernel, and no updates.
- An installation is tested for real in CI, in containers of older Debian and
  Ubuntu images (`deploy/test-updates.sh`). The restart itself is not.

## Alternatives considered

- **Installing by schedule.** Ubuntu's unattended-upgrades does that for
  security fixes already, and is on by default there. A schedule that also
  restarts servers needs to move apps away first.
- **A shell on the server in the dashboard.** It does more, but asks people to
  know apt, and is a much larger thing to hand out.

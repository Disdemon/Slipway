# ADR-129: Upgrades that survive a reboot

- **Status:** Accepted
- **Date:** 2026-12-31

## Context

slipd upgrades itself ([ADR-029](0029-self-upgrade.md)): a helper apart from slipd saves the
database, installs the new slipd, and puts both back if it is not healthy. The helper was
made for one run. A reboot in the middle ended it, and then:

- an orderly reboot while the new slipd was checked put the old binary back but not its
  database. The old slipd refuses a database a newer one has changed, so it never started again;
- after a power cut nobody checked the new slipd, and the servers were never upgraded;
- the rollback emptied the database first and loaded the dump after that. Cut off in between,
  or with a dump that does not load, nothing was left;
- the dump of the version before was deleted before the new one was written;
- an agent's rollback timer was gone after a reboot, and a bad agent stayed;
- after a rollback, servers refused the older slipd's plans, which had older numbers than the
  ones they knew.

Running the installer again skipped all of it: no dump, no way back.

## Decision

### A plan on the disk

An upgrade is a file with the step it is at: save the database, move Postgres, install the
new slipd, check it, or undo it. Each step can be done again from its start. A service,
`slipd-upgrade`, follows the plan. It is a file in `/etc/systemd/system` and starts with the
server as long as there is a plan; when the upgrade is over both go.

**The order makes it safe, and not a lock on slipd's start.** Whatever moment the power goes,
the slipd that is installed is one that can read its database:

- forward, the new slipd is installed only after the dump is whole and on the disk;
- back, the database is restored first and the old binary second, because a newer slipd can
  change an older database again, and an older one refuses a newer one.

So slipd may start before the helper does, and nothing has to hold it back.

When the server shuts down, the helper stops and leaves the plan as it is. That is no reason
to roll back. A new slipd that was cut off three times while it was checked is one: it may be
what restarts the server.

### The database goes back as a whole

The restore is one transaction that empties and loads. If it fails, the database is what it
was. In the same transaction every server's number goes up by a million, as after a restore
from a backup, so servers take the older slipd's plans. Dumps are deleted only after an
upgrade went well, and the newest two are kept.

### Long changes are not a hanging slipd

The new slipd writes down which change of the database it is making. That time does not count
toward the three minutes it has to answer; a single change has 30 minutes. A slipd that hangs
outside of one is still rolled back.

### Undo

`slipd upgrade undo` goes back to the version before the last upgrade, with its database as
it was then. It asks first, because everything changed since is lost.

### Agents

The timer that puts an agent back stays, and next to it a service that starts with the
server and does the same. Both run the old agent, so a new one that does not start is no
obstacle. When the upgrade is confirmed both go.

### Slipway's own Postgres

The container was made once from `postgres:17` and never again, so it never got a fix. The
image is now pinned to a minor version, and an upgrade moves to the one the new slipd names:
after the dump, on the same volume, with the old container kept until the new one answers. It
does so only for a newer minor version of the same major one and the same Debian, and only
when the container is as the installer made it. A new major version needs its data moved, and
another Debian may sort text differently, which breaks indexes.

### The installer hands over

Run again on a server where slipd runs, the installer has that slipd upgrade to the release
it downloaded and checked. It replaces the files itself only when slipd does not run or has
that version already, refuses a release older than the installed one, and stops when the disk
is nearly full. It writes each program next to the old one and swaps them.

The docs take the installer from the latest release, not from `main`. That one is signed, and
was tested with the programs it installs.

### What may become a release

- Every action in every workflow is pinned to a commit. Renovate moves them, and waits until
  a version is a week old.
- The jobs that sign files run only cosign. Jobs that may push do not read a cache.
- A tag is released only if its commit is on `main` and CI passed there.
- Every pull request and every night, CI looks for known holes in the Go and JavaScript
  libraries. Nothing but `SA` checks of staticcheck: those are mistakes, the others are taste.

Someone who can push a tag can also change the workflow in it. So these help against
accidents, and against others only together with settings on GitHub:

- a ruleset for tags `v*`: only the maintainers create them, nobody moves or deletes them;
- an environment `release` with a required reviewer, for tags `v*` only;
- a ruleset for `main`: pull requests only, CI must pass, no exception for the Actions bot.

## Consequences

- The version that is left does the work of an upgrade. All of this protects upgrades that
  start from the first release that has it. A newer slipd does notice at its start when an
  older one's helper was cut off after installing it, and finishes that upgrade.
- An upgrade from v0.4.1 or older that an orderly reboot cut off can still leave the old
  slipd with a newer database. Running the installer again mends it.
- A rollback still loses what was changed in Slipway while the new version ran.
- An upgrade that is cut off three times goes back, also if the new version was fine.
- While Postgres moves, slipd is stopped anyway, so nobody sees more than before.
- A release can wait for a person up to three times: to sign, to publish the probe's image
  and to publish the release.

## Alternatives considered

- **Holding slipd back at boot until the helper is done.** It was built and taken out again:
  with the right order it protects from nothing, and a helper that hangs would have kept
  slipd down.
- **Restoring into a second database and swapping the names.** Also safe, but it needs a user
  that may create databases and has to end every connection. One transaction needs neither.
- **Keeping the tag `postgres:17`.** New servers would get what is newest that day, old ones
  nothing, and no two servers would be known to run the same.
- **Testing the installer of `main` with the latest release.** It would find mistakes after
  people could already run into them. Taking the installer from the release leaves nothing to
  test apart.

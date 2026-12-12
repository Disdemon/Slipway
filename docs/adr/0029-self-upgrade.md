# ADR-029: Safe self-upgrade

**Status:** Accepted

## Context

Upgrading Slipway meant running `install.sh` again on every server, by
hand. A bad release, or one whose migration broke slipd, had no way back:
the old binary refuses a database migrated past it, and nothing kept the
database as it was. Coolify and Dokploy upgrade from the dashboard; neither
rolls back on its own.

## Decision

**Where it starts.** From the dashboard (Settings → Slipway version, with an
Update marker in the sidebar when a release is newer), from `slip upgrade
latest` or `slip upgrade vX.Y.Z`, or on the server with `sudo slipd
upgrade`. slipd looks for a new release on GitHub once a day
(`SLIPD_UPDATE_CHECK=off` stops it) and never upgrades on its own.

**Fetching.** slipd downloads its own binary and slip-agent for amd64 and
arm64 from the release, checks each against the release's SHA256SUMS, and
runs the new slipd with `-version`, which catches a wrong or broken file
before anything stops. `slipd upgrade --binaries DIR` takes the release
from a folder instead. Releases are kept in `/var/lib/slipd/releases`, the
running one and the new one only.

**Replacing slipd.** slipd writes a plan (root-only: it holds the database
URL) and starts `slipd upgrade apply` in its own systemd unit,
`slipd-upgrade`, which outlives slipd's. It:

1. stops slipd;
2. dumps slipd's database with `pg_dump` from the Postgres image, the
   database URL passed in the environment, not on the command line;
3. keeps the running binary as `slipd.previous` and installs the new one;
4. starts slipd, and waits up to 3 minutes for it to answer with the new
   version, then 20 seconds more without systemd restarting it.

If the new slipd does not pass, the step stops it, puts the old binary
back, drops the database schema and restores the dump, and starts the old
slipd. If even that fails, the upgrade is marked failed with where the dump
and the old binary are. Apps keep running throughout: only the control
plane stops.

The status of the upgrade lives in a file in slipd's data directory, not
the database, so it survives the restore. The slipd that starts afterwards,
new or old, reads it, puts the outcome in the audit log (`slipd.upgrade`,
`slipd.upgrade_rolled_back`) and goes on.

**The servers.** Once the new slipd is up, it upgrades every connected
server whose agent runs another version: one server first, then the rest
in waves of about a quarter, each after the one before. The control
plane's own server goes last, because its edge proxy serves the dashboard.
For each server slipd asks the agent, over its existing connection, to
upgrade. The agent:

1. downloads slip-agent from slipd (`GetAgentBinary`) and checks its
   SHA-256;
2. keeps its running binary as `slip-agent.previous`;
3. sets a systemd timer, `slip-agent-upgrade-guard`, that runs the old
   binary in about 7 minutes to put itself back;
4. installs the new binary and exits, so systemd starts it.

slipd waits for the server to connect on the new version, report, and run
as many workloads as before. Then it tells the agent to keep the new one,
which stops the timer. If the agent does not come back, slipd tells it to
roll back now; if slipd cannot reach it, the timer does it anyway. The
rollout stops at the first server that rolls back, and the servers after
it stay on their version. The agents lose slipd while it restarts on the
new version: within two minutes of losing a connection that worked, an
agent tries again at least every 5 seconds, and a rollout in the 90 seconds
after slipd starts first waits for servers that are not connected yet. A
server still away after that, or one that runs an agent too old
to upgrade itself, or does not run the agent under systemd is skipped and
says so; such a server takes `install.sh` again. `slip upgrade servers` and
the dashboard start a rollout on its own, for servers left behind.

## Consequences

- A rollback loses what changed in the minute or so the new slipd ran,
  while it was failing its health check.
- The dashboard is away while slipd restarts; it looks again every few
  seconds and shows the progress when slipd is back.
- Upgrades need the control plane installed with `install.sh` (systemd,
  Postgres reachable by the Postgres image); otherwise the dashboard says
  why it cannot upgrade, and the agents can still be brought to slipd's
  version.
- Releases are trusted on their checksums, from GitHub over HTTPS. Signing
  them (backlog item 31) would let slipd check who made them.
- Agents released before this change cannot upgrade themselves; they take
  `install.sh` once more.

## Alternatives considered

- **Down-migrations instead of a dump.** No dump to store, but a
  down-migration can drop data (the audit tables, for one), and every
  migration would need a tested one.
- **Only migrations the previous version tolerates.** The lightest at
  upgrade time, but a lasting rule on every change, and a broken binary
  would still need the old one put back.
- **Each server downloading from GitHub.** Simpler, but every server would
  need to reach GitHub; through slipd, only the control plane does.

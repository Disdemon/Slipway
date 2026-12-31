---
title: Upgrades
description: Upgrade slipd and your servers from the dashboard or the CLI, and how Slipway rolls back if the new version is not healthy.
sidebar: { order: 1 }
---

Slipway upgrades itself, when you tell it to. It never upgrades on its own.

## Hear about new versions

slipd looks for a new release on GitHub once a day. When there is one:

- Admins see **Update** in the sidebar, and a message in the inbox and on the home page.
- Your [alert channels](/guides/logs-metrics-alerts/#channels) get one message, such as an email or a Slack message. It says what the release is about and whether it, or one you skipped, fixes a security problem.

The message is the rule **New version of Slipway** (`update_available`). Switch it off for everyone, or for one channel, like any other rule. A channel that gets only some rules needs it added. PagerDuty never gets it, because it is news and not an incident.

```sh
slip alerts rule update_available off
```

## Start an upgrade

Any of these:

- The dashboard: Settings → Updates.
- The CLI:

  ```sh
  slip upgrade                  # versions, and how the last upgrade went
  slip upgrade latest           # slipd to the latest release, then every server
  slip upgrade vX.Y.Z           # to that release
  slip upgrade servers          # only the servers whose agent is behind slipd
  ```

- On the control plane's server:

  ```sh
  sudo slipd upgrade
  ```

Slipway only goes forward: a release older than the running one is refused, however well signed. On the control plane's server, `sudo slipd upgrade --version vX.Y.Z --allow-downgrade` goes back anyway. An older slipd refuses a database that a newer one has migrated, so this rolls back unless no database changes came between.

`slip upgrade` waits until the upgrade is over. Pass `--no-wait` to return once it has started. The dashboard is away while slipd restarts, then shows progress when it is back. Your apps keep running: only the control plane stops.

Some releases bring a new version of Caddy, the web server in front of your apps. Then the websites on each server are away once for a moment, about a second, while it is replaced. The [release notes](https://github.com/Disdemon/Slipway/releases) say so, and what else works differently afterwards. Read their first part before you upgrade.

Upgrades need the control plane installed with `install.sh`. Otherwise the dashboard says why it cannot upgrade.

## What happens to slipd

1. slipd downloads its own binary and `slip-agent` from the release. It checks that the release's `SHA256SUMS` was [signed](/operations/verifying-releases/) by Slipway's release workflow for that version, then each file against it. If either check fails, the upgrade stops and nothing changes.
2. It stops, and saves its database with `pg_dump`.
3. It keeps the running binary as `slipd.previous` and installs the new one.
4. It starts the new slipd and waits for it to answer with the new version.

If the new slipd is not healthy, the old binary is put back, the database is restored from the dump, and the old slipd starts again. A rollback loses what changed in the minute or so the new slipd ran. The result is in the audit log as `slipd.upgrade` or `slipd.upgrade_rolled_back`.

Slipway also makes a [control-plane backup](/operations/control-plane-backup/) before every self-upgrade. `slipd upgrade --skip-backup` goes without.

## What happens to the servers

Once the new slipd is up, it upgrades every connected server whose agent runs another version:

- One server goes first. Then the rest go in waves of about a quarter, each after the one before.
- The control plane's own server goes last, because its edge proxy serves the dashboard.
- Each agent downloads the new binary from slipd, checks its SHA-256, and keeps the old one. A timer puts the old one back in about 7 minutes if nothing confirms the new one.
- slipd waits for the server to reconnect on the new version and run as many workloads as before, then tells the agent to keep it. If the agent does not come back, it rolls back.
- A server that rolls back stops the rollout. The servers after it stay on their version.

The installer leaves its release's agents, with their signature, in slipd's data directory, so slipd can hand them to servers while GitHub or Sigstore is unreachable. If it has no copy, as after an install from your own build, slipd downloads and checks them when the first server asks, and needs both reachable then. An upgrade to a new release always needs them.

A server that is still away, runs an agent too old to upgrade itself, or does not run the agent under systemd is skipped, and the upgrade says so. Run the installer again on such a server.

## Run the installer again

The installer is also an upgrade. Running it again replaces the binaries and restarts the services, keeping `/etc/slipway` and all data:

```sh
curl -fsSL https://raw.githubusercontent.com/Disdemon/Slipway/main/deploy/install.sh | sudo sh -s -- --domain slip.example.com --email you@example.com
```

Use `--version vX.Y.Z` to pick a release. See [Install](/start/install/).

## Learn more

- [ADR-029: Self-upgrade](/adr/0029-self-upgrade/)
- [ADR-015: Install](/adr/0015-install/)
- [ADR-055: Signed releases](/adr/0055-signed-releases/)

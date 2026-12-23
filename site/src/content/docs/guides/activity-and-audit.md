---
title: Activity and audit
description: See what changed and what broke in a project, and keep a tamper-evident record of who did what.
sidebar: { order: 17 }
---

Slipway keeps two records. The **Activity** timeline answers "what changed before this broke?". The **audit log** answers "who did what, from where?".

## The Activity timeline

Each project's **Activity** tab is its timeline, newest first, for every member who can see the project.

- **Changes:** deploys and rollbacks, settings changes, scaling, restores, AI plans and cron job edits.
- **Skips:** pushes that did not build a service, with why: its [watch paths](/guides/deploying/#watch-paths) or a skip marker.
- **Breakages:** alerts, with how long they fired, failed backups and drills, and failed, timed-out or missed cron runs.
- Each change says what changed by name, never a value: "image 1.27 → 1.28", "set variable DATABASE_URL", "replicas 2 → 3".
- Admins also see who made each change and from where.

You can filter by service, environment and time, and show everything, only changes or only problems. Each event links to its service's tab.

```sh
slip timeline --project shop                           # the newest events
slip timeline --project shop --service web --since 24h
slip timeline --project shop --environment staging --limit 100
```

### Chart markers

A service's charts mark each deploy and change with a dashed line, red for a failed deploy, and each alert with a red band. Hover one to see what changed. A server's charts do the same for its services.

See [Logs, metrics and alerts](/guides/logs-metrics-alerts/).

## The audit log

The audit log records:

- every change made through the dashboard, the CLI or the API (refused requests too);
- sign-ins, including failed ones, and sign-outs;
- reads that reveal secrets: a webhook secret, a backup download, an audit export;
- what Slipway did on its own: builds from a push, previews, automatic rollbacks, scheduled backups and audit pruning;
- shell sessions, with each line typed (see [Cron jobs, shell and files](/guides/cron-and-shell/)).

Each entry has the time, who (a user, an API token and its owner, or slipd), their address, the action (such as `service.env.set`), the project, environment and target, the status, and details. Secret values in the details are replaced by `[redacted]`.

See it in Settings → Logs and audit → Open, which has filters, entry details and CSV or JSON export, or on a project's Activity tab (Admins), or with the CLI:

```sh
slip audit --since 24h --action service. --limit 50    # a prefix matches a group of actions
slip audit --actor sam@example.com --project shop --json
slip audit export --format csv -o audit.csv            # to standard output without -o
slip audit verify                                      # check that no entry was changed or removed
slip audit retention                                   # show how long entries are kept
slip audit retention 365                               # set it; 0 keeps them for good
```

Filters are `--actor`, `--action`, `--project`, `--since` and `--until`. Times are RFC 3339 or a while ago, such as `24h` or `7d`.

### The hash chain

Entries are numbered without gaps. Each entry's hash is an HMAC-SHA256 of the previous entry's hash and its own fields, under a key the master key wraps. The database refuses to update or delete entries.

`slip audit verify`, or **Check the chain** in the dashboard, reports the first entry that is missing, out of place or changed.

:::note
Without the master key, nobody can change an entry in the middle of the chain unseen. Someone who can write to the database can still cut entries off the end or the start. Keep the master key safe. See [Control-plane backup](/operations/control-plane-backup/).
:::

### Retention

Entries are kept for a year by default. The owner can pick 7 to 3650 days, or keep them for good, in Settings or with `slip audit retention`. Pruning runs hourly and adds an `audit.prune` entry.

## Learn more

- [ADR-043: Project timeline](/adr/0043-project-timeline/)
- [ADR-028: Audit log](/adr/0028-audit-log/)

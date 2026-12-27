# ADR-014: Metrics, log search and alerts

- **Status:** Accepted; log storage added by [ADR-051](0051-stored-logs.md), thresholds by [ADR-054](0054-telegram-and-alert-thresholds.md)
- **Date:** 2026-12-11

## Context

After deploys, builds, databases and AI diagnosis, the main gap was seeing how
services behave and hearing when they break. Users of Dokploy and Easypanel
mostly add Grafana, Loki and Uptime Kuma for this. Slipway should cover the
common cases itself, with nothing extra to run. The user chose:

- Metrics stored in slipd's Postgres for 7 days, as one-minute points; agents
  sample every 10 seconds.
- Logs: a live tail and a search over a container's recent output, run on the
  node. No central log store.
- Alert channels: Discord and a generic signed webhook. (Slack and email
  came next, with rules picked per channel: see
  [ADR-023](0023-slack-and-email-alerts.md).)
- Alert rules: a fixed set of built-in rules, each switched on or off. Custom
  thresholds come later.

## Decision

### Metrics

Each agent runs a sampler (`internal/observe`). Every 10 seconds it reads
the host's CPU, memory and network from `/proc`, the disk holding Docker's data
directory, and each of its workloads' containers through the Docker stats API
(one-shot, so a read takes no seconds-long sample). It averages each minute and
sends the minute to slipd in a new agent RPC, `ReportMetrics`. A minute that
cannot be sent waits in memory, up to 60 of them, so a short outage loses
nothing and a long one costs at most an hour of memory.

- Host CPU is a share of all cores (100% is every core busy); a container's is
  a share of one core, as `docker stats` shows it.
- Memory used leaves out the page cache (`inactive_file`), as `docker stats`
  does. A container limit at or above the host's memory means no limit.
- Network is bytes per second, from counter differences. Host network leaves
  out loopback and Docker's own bridges, so traffic is not counted twice.
- A container's restart count comes from Docker; a new container (a deploy)
  starts again from its own count.

slipd checks what it receives: at most 120 minutes and 1000 workloads per
call, minutes within the last two hours (and not ahead by more than five
minutes), and only workloads it has placed on that node. Values are clamped to
sane ranges. Points go into `node_metrics` and `workload_metrics`, one row per
minute per node or workload, and are deleted after 7 days, once an hour.
(Since ADR-101 they become one row an hour then, kept for 30 days.)

Charts read a range at a fixed step, averaged in SQL with `date_bin`:

| Range | Step |
|---|---|
| 1h | 1 minute |
| 6h | 1 minute |
| 24h | 5 minutes |
| 7d | 30 minutes |

At most about 360 points come back, whatever the range. A missing minute
leaves a gap in the line, not a slope.

Postgres is enough here: a server with 50 services writes 51 rows a minute,
about 500,000 rows a week. A time-series database would be another thing to
run and back up for no gain at this size.

### Logs

`slip logs` and the Logs tab already read a container's output from its node.
They gain two things, both done on the node so nothing new is stored:

- **Follow:** `since` returns only lines after a time. The dashboard and
  `slip logs -f` ask every 2 seconds (the CLI: every second) for the lines
  after the last one shown. This is polling, not a stream. It needs no
  long-lived connection through the agent tunnel, and a line is late by at
  most one poll.
- **Search:** `q` keeps lines containing the text, ignoring case, among the
  last 5000 lines (`search_lines`, up to 20,000), and returns the newest
  matches.

A real log store (retention past the container's own log, search across
services) is still to come. It belongs with a log driver that ships lines off
the node, not with this.

### Alerts

Seven built-in rules, all on by default:

| Rule | Fires when |
|---|---|
| `service_down` | the node is connected and reports the container failed or stopped for 2 minutes |
| `deploy_failed` | a service's newest build failed (ADR-068), or its newest deploy that was not an automatic rollback; resolves when a later deploy succeeds |
| `restart_loop` | a container restarted 3 or more times in 10 minutes |
| `node_offline` | an agent has not been connected for 2 minutes |
| `disk_full` | a node's newest sample has its disk more than 90% full |
| `memory_high` | a container uses more than 90% of its memory limit |
| `backup_failed` | a database's newest backup failed; resolves when one succeeds |

slipd checks them every 30 seconds. The 2-minute grace for `service_down`
and `node_offline` means a restart or a network blip does not page anyone.
The grace is counted in memory, so a slipd restart starts it again, which only
delays an alert.

An alert is a row in `alerts`, identified by its rule and its subject (a
service's or node's ID). A unique partial index allows one firing row per
rule and subject, so two checks at once cannot fire it twice. A new condition
fires and is sent. A firing alert whose condition is gone is resolved and
sent again as resolved. Switching a rule off resolves its alerts without
sending anything. Resolved alerts are kept 30 days.

### Channels

- **Discord:** the URL must be an `https` Discord webhook
  (`discord.com/api/webhooks/…`, also `discordapp.com` and the
  `ptb.` and `canary.` hosts). Slipway posts one embed: red while firing,
  green once resolved, linking to the service in the Control Center when slipd
  knows its public URL. Mentions are switched off, because an alert's message
  can contain a container's text.
- **Webhook:** any `http` or `https` URL gets a JSON body,
  `{type, alert, rule_name, url}`, where `type` is `alert.firing`,
  `alert.resolved` or `alert.test`. Each request is signed:
  `X-Slipway-Signature: v1=<hex HMAC-SHA256 of "<timestamp>.<body>">`, keyed
  with a secret Slipway makes and shows once. The timestamp is in
  `X-Slipway-Timestamp`, so a receiver can refuse old or replayed requests.

Sends time out after 10 seconds and do not follow redirects, so an alert
cannot be sent somewhere the user did not set. Each channel records when it
last sent and the last error. A **Send test** button and
`slip alerts channel test` check a channel on the spot. The API never shows a
channel's full URL, because a Discord webhook URL contains its token, and
never shows a webhook's secret after it is made. Up to 20 channels.

## Consequences

- One dashboard covers what took three extra tools, and a fresh install alerts
  on the common failures with no setup beyond adding a channel.
- Metrics cost each node one Docker API call per container every 10 seconds,
  and slipd one insert per node a minute.
- Rules are fixed. Thresholds per service, more channels (email, Slack,
  Telegram) and uptime checks against a service's public URL are later work.
- Log search reads only what Docker still holds for the container. A
  container replaced by a deploy takes its log with it, except for the output
  of a failed deploy, which ADR-013 keeps.

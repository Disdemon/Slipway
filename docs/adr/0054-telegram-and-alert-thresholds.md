# ADR-054: Telegram alerts and tunable thresholds

- **Status:** Accepted
- **Date:** 2026-12-13

## Context

[ADR-014](0014-observability.md) shipped fixed alert rules and left custom
thresholds for later; [ADR-023](0023-slack-and-email-alerts.md) added Slack and
email. Two things were still missing. Small teams often watch a Telegram group
rather than a Discord or Slack workspace. And one set of numbers does not fit
every project: 90% of memory is normal for a cache and an incident for an API.

The user chose Telegram alone as the new channel for now, and thresholds with
global defaults that a project can override.

## Decision

### Telegram channel

A Telegram channel is a bot token and a chat ID. Slipway calls the Bot API's
`sendMessage` with `parse_mode: HTML`: a bold title, the alert's message, the
time, and a link to the service or server in the Control Center when slipd
knows its public URL. Link previews are off.

- **The token is a secret.** It is sealed at rest like a webhook's signing
  secret ([ADR-027](0027-secrets-at-rest.md)) and never shown again: not in
  lists, not in the reply that creates the channel, not in the audit log, and
  not in delivery errors, although it is part of the request's path. Only a
  token of the form BotFather gives is accepted, so nothing else can get into
  that path.
- **Text from containers stays text.** It is HTML-escaped, and an invisible
  word joiner follows every `@`, so a log line cannot mention anyone.
- A refusal keeps Telegram's `description`, such as `Bad Request: chat not
  found`, on the channel.
- Rules per channel, **Send test** and the 20-channel limit work as for the
  other kinds. `slip alerts channel add --telegram CHAT_ID` reads the token
  from standard input, so it stays out of the shell's history.

### Thresholds and durations

Each built-in rule may have a **threshold** (a percentage, a number of
restarts, or days) and a **duration** (how long the condition must hold before
the alert fires; for a restart loop, the window restarts are counted in).
Rules that fire on an event, such as a failed deploy, backup or cron run, have
neither: they can only be switched on or off.

| Rule | Threshold (built in) | Duration (built in) | A project can override |
|---|---|---|---|
| `service_down` | | 2 minutes | yes |
| `deploy_failed` | | | on or off |
| `restart_loop` | 3 restarts | within 10 minutes (at most 1 hour) | yes |
| `node_offline` | | 2 minutes | no |
| `disk_full` | 90% | at once | no |
| `memory_high` | 90% | at once | yes |
| `cpu_high` (new) | 90% | 10 minutes | yes |
| `backup_failed`, `cron_failed`, `cron_skipped`, `drill_failed` | | | on or off |
| `uptime_down` | | at once | yes |
| `cert_expiring` | 14 days | | yes |
| `pitr_behind` | | 15 minutes | yes |

**`cpu_high` is a new rule.** CPU was on the list of numbers to tune, and no
rule watched it. It compares a service's CPU with its CPU limit, or with all
its server's CPUs when it has no limit, so a busy single-threaded service on a
large server does not page anyone. It waits 10 minutes by default, so a burst
of requests does not either.

**Two levels.** Admins set values for everyone (`PUT
/api/v1/alert-rules/{rule}`, **Settings → Alerts**, or the Alerts page).
Developers, who can already change a project's other settings
([ADR-031](0031-teams-and-roles.md)), override them for a project (`PUT
/api/v1/projects/{project}/alert-rules/{rule}`, or the project's Settings tab).
Each value is resolved on its own: the project's, else everyone's, else the
built-in one. The API and both pages say which of the three it is. `DELETE` on
the same path forgets what was changed at that level.

A project can switch a rule off, never on: a rule switched off for everyone
stays off, as ADR-023 has it. Rules about servers (`disk_full`,
`node_offline`) cannot be overridden, because a server carries many projects.

**Durations and restarts.** The wait is counted in slipd's memory, as ADR-014
had it for the 2-minute grace. An alert that is already firing keeps firing for
as long as its condition holds, so restarting slipd, or lengthening a duration,
no longer resolves it and fires it again. After a restart, and whenever a
server is offline, what runs there is unknown until it reports, so a firing
`service_down` alert about it stays. Maintenance mode
([ADR-053](0053-domain-rules-and-maintenance.md)) still ends it, without a
message, whether or not the server has reported.

A restart loop's window is at most an hour: each check reads that much of
every service's samples, and one project's setting must not cost the rest.
A `cpu_high` alert resolves only once the service is 5 points under the
threshold, so one hovering there does not fire again and again.

`uptime_down`'s duration delays the alert only. A check's status, its uptime
figures and the incident on a status page are unchanged
([ADR-041](0041-uptime.md)).

**Audit.** `alert.rule.set`, `alert.rule.reset`, `alert.rule.project.set` and
`alert.rule.project.reset`, with the values sent.

**Not in `slipway.toml`.** The file describes an environment's services and
databases; no project setting lives in it, so these do not either.

## Consequences

- Channels that get every rule start getting `cpu_high` after the upgrade.
- Lowering a threshold can fire alerts for many services at the next check;
  raising it resolves them, with a message.
- Thresholds are per project, not per service or per server.
- Migration 0042 adds the channel kind, two columns to `alert_rules` and the
  `project_alert_rules` table. Going down removes Telegram channels.

## Alternatives considered

- **Per-service thresholds.** Finer, but many more places to look when asking
  why something did or did not alert; a project is where a team's habits
  already differ.
- **Custom rules over any metric.** A query language to learn and test, for
  what a number on a built-in rule covers.
- **A shared Slipway bot.** No token to create, but every install's alerts
  would pass through a service this project would have to run.

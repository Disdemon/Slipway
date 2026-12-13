---
title: Logs, metrics and alerts
description: Read a service's output, see its CPU and memory, and send alerts to Discord, Slack, email or a webhook.
sidebar: { order: 13 }
---

## Logs

A service has a **Logs** tab. From the command line:

```sh
slip logs --project shop web                  # the end of the service's output (200 lines)
slip logs -f --grep error --project shop web  # follow it, matching lines only
slip logs --lines 500 web                     # up to 1000 lines
slip logs --failed web                        # the output of the last failed deploy's container
```

- `--grep TEXT` keeps lines containing the text, ignoring case. It searches the last 5000 lines by default; `--search-lines N` goes back further, up to 20000.
- `-f` keeps printing new lines as they come.
- Logs are read from the server on request. Slipway does not store them, so a container replaced by a deploy takes its output with it. The output of a failed deploy is kept, which is what `--failed` shows.

## Metrics

Every server sends its CPU, memory, disk and network once a minute, and so does each service. Slipway keeps 7 days.

```sh
slip metrics --project shop --range 24h web   # CPU, memory and network
slip metrics --node <node-id>                 # a server instead of a service
```

The dashboard has a **Metrics** tab on each service and charts on each server's card. Charts mark each deploy and change with a dashed line and each alert with a red band. See [Activity and audit](/guides/activity-and-audit/).

## Alert rules

These rules are built in and on by default:

| Rule | Fires when |
|---|---|
| `service_down` | a connected server reports the container failed or stopped for 2 minutes |
| `deploy_failed` | a service's newest deploy failed (not counting an automatic rollback) |
| `restart_loop` | a container restarted 3 or more times in 10 minutes |
| `node_offline` | a server has not been connected for 2 minutes |
| `disk_full` | a server's disk is more than 90% full |
| `memory_high` | a container uses more than 90% of its memory limit |
| `backup_failed` | a database's newest backup failed |

Other parts of Slipway add rules too: `cron_failed` and `cron_skipped` ([Cron jobs and shell](/guides/cron-and-shell/)), **Site down** and **Certificate expiring** ([Uptime and status pages](/guides/uptime-and-status-pages/)), **Restore drill failed** and **Point-in-time recovery behind** ([Backups and restores](/guides/backups-and-restores/)). Run `slip alerts rules` for the full list.

Slipway checks every 30 seconds. An alert is sent when it fires and again when it recovers. Switching a rule off resolves its alerts without sending anything.

```sh
slip alerts                      # what is firing, then recent resolved alerts
slip alerts rules                # the rules and whether each is on
slip alerts rule restart_loop off
```

## Channels

A channel is where alerts go. Add up to 20.

```sh
slip alerts channel add --discord https://discord.com/api/webhooks/...
slip alerts channel add --slack https://hooks.slack.com/services/...
slip alerts channel add --email ops@example.com --rules service_down,backup_failed
slip alerts channel add --webhook https://example.com/hook --name pager
slip alerts channels             # each channel and the rules it gets
slip alerts channel test 2       # send a test message
slip alerts channel rules 2 all  # or a list: service_down,deploy_failed
slip alerts channel rm 2
```

- **Discord** and **Slack** use an incoming webhook URL. Messages link to the service or server in the Control Center.
- **Email** goes through one SMTP server that you set once (below). A channel is a list of addresses. A resolved alert replies to the one that fired, so mail apps show them as a thread.
- **Webhook** gets a JSON body with `type` (`alert.firing`, `alert.resolved` or `alert.test`), `alert`, `rule_name` and `url`. Each request is signed with `X-Slipway-Signature` (an HMAC-SHA256 of the timestamp and body, with a secret Slipway shows once) and carries `X-Slipway-Timestamp`, so a receiver can refuse old requests.
- Each channel gets every rule unless you pick some with `--rules`. A channel with no list also gets rules added later.

Slipway only sends alerts. There is no digest email.

### SMTP

```sh
echo "$SMTP_PASSWORD" | slip alerts smtp set --host smtp.example.com --from alerts@example.com \
  --port 587 --security starttls --user alerts
slip alerts smtp test you@example.com
slip alerts smtp                 # show it
slip alerts smtp rm              # forget it; email channels fail until one is set again
```

`--security` is `starttls` (the default), `tls` or `none`. With `--user`, the password is read from standard input. In the Control Center, SMTP is under Settings.

In the dashboard, **Alerts** lists what is firing, the rules and the channels.

## Learn more

- [ADR-014: Observability](/adr/0014-observability/)
- [ADR-023: Slack and email alerts](/adr/0023-slack-and-email-alerts/)

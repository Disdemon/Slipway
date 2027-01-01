---
title: Logs, metrics and alerts
description: Read and search a service's logs and requests, send them elsewhere, see its traffic, CPU and memory, and get alerts.
sidebar: { order: 14 }
---

## Home

The first page of the dashboard says whether all is well. If not, it lists what needs attention, and each line opens the page where you deal with it: a failed deploy, an app that keeps crashing, a server that is not connected, a fix that waits for your approval.

Below that are your projects with their requests over the last 24 hours, the latest activity in all of them, and your servers. Admins also see what is still worth setting up, such as backups of Slipway itself. Press `G` then `H` to get there from anywhere.

## The project map

A project opens on a map of its services, with lines from each to the databases and services it uses.

- While a service builds, its card shows the command the build is at, the step within its Dockerfile's stage, and how long it has taken.
- Along the foot of each card is its last hour: the requests of an app with visitors, or the CPU the service used. It is red while something is wrong.
- Above an app is how many requests it gets a minute, over the last five complete minutes. It turns red when 5% or more of them fail. Click it for the app's traffic.
- Lines with running dashes are apps that send each other something now: the dashes go from the app that calls to the one that answers, Point at an app, or open it, for how much that is, both directions together. Click the number for [who that app talks to](#traffic-between-apps).
- A right click on a service, or its **⋯** button, opens its logs, variables or shell, or restarts it. **Restart** starts fresh containers of the same version, which take over once they are healthy.

What is wrong is named at the top of the map: an app that crashes or did not deploy, and one that runs but fails 5% or more of its requests.

On a phone the map is a list that starts with what is wrong, with buttons to read the logs or restart. You can [install Slipway there](/guides/on-your-phone/) and get notifications.

## An app's Overview

An app opens on its **Overview** tab:

- **The last 24 hours**: its requests, how many failed, how long a typical one took, and its memory against its limit. An app without visitors shows its CPU, memory and restarts instead.
- **Where it is**: its domains, the private address other apps use, and the servers it runs on.
- **Works with**: the databases and apps it uses, and those that use it, with how each is doing.
- **Deployments**: what runs now and the versions before it. **Roll back** on the one before runs it again.

When the app is broken, the way out comes first: a proposed fix that waits for your approval, what changed last with **Roll back** beside the last version that was deployed before it, and the last lines the app wrote.

## Logs

A service has a **Logs** tab. From the command line:

```sh
slip logs --project shop web                  # the end of the service's output (200 lines)
slip logs -f --grep error --project shop web  # follow it, matching lines only
slip logs --lines 500 web                     # up to 1000 lines
slip logs --failed web                        # the output of the last failed deploy's container
```

- `-f` keeps printing new lines as they come. With `-f`, `--grep` filters what it follows.
- `--failed` shows the output of the last deploy that failed.

In the dashboard, **Logs → Live** shows the running container and **Logs → History** searches the stored logs.

### Read them

- Lines written as JSON or logfmt (`level=info msg="Order placed" ms=12`) are taken apart: the message comes first and the fields most lines have become columns. **Columns** chooses others.
- Click such a line to see all its fields. **Only these** and **Not these** search for that value or leave it out. **What else was printed then** shows the minute around it, requests included.
- Warnings are amber and errors red, going by the level a logger writes or the word a line starts with.
- The bars above the lines show how many there were, and how many were warnings and errors. Click a bar, or drag over several, to see only that time. On **Live** they cover the last hour.
- Servers count for up to 8 seconds. If there are too many lines for that, the page says how far back the bars go: choose a shorter time or a filter.

The address of the page has your search in it, so you can send it to a colleague. The pin next to the bars keeps the search on your Home, with its bars and its newest lines.

### All services together

A project's own **Logs** page has the lines of every service in the environment in one list, in order of time, with the service's name and color on each. Show errors alone, pick some of the services, or search. **History** searches what is stored, for up to 40 services at once. Click a name to open that service's own logs.

A project's **Metrics** page adds up the requests, CPU, memory and network of the environment, and lists what each service uses, the hungriest first.

## Search stored logs

Each server keeps the output of its services' containers, so it is still there after a deploy replaces them. The output of a pre-deploy command, a cron run or a build is not among it: it is kept with its deploy, run or build. Any of `--since`, `--until`, `--grep`, `--field`, `--level`, `--http` or `--all` searches it:

```sh
slip logs --grep "connection refused" web         # every stored line with this text
slip logs --since 2h --until 1h web               # a stretch of time: ago, or 2026-12-13T10:00:00Z
slip logs --level error --since 3d web            # errors, or --level warn for warnings too
slip logs --field 'ms>1000' web                   # lines whose field matches
slip logs --field 'status>=500' --http web        # failed requests
slip logs --all --since 15m web                   # output and requests together
```

- `--grep` ignores case.
- `--level` goes by the level a logger writes, or the word a line starts with. For requests, `error` is a status of 500 or more and `warn` one of 400 or more.
- `--field` works on lines that are JSON objects or logfmt. It takes `=`, `!=`, `>`, `>=`, `<`, `<=` and `~` (contains), and dots for nested fields (`user.id=42`). Give it several times to require all of them.
- A search returns the newest 200 matches (`--lines`, up to 1000) and says how to get older ones.
- You can run 2 searches at once, and 30 a minute after a burst of 20. A server runs 4 at a time. One more waits up to 5 seconds, and then the server names itself as not searched. After 8 seconds of searching it answers with what it has, and you can get older matches from there.
- What is not UTF-8 text is stored with `\uFFFD` in its place.
- A search asks every server the service may have run on. It names the ones it could not reach: their lines are searchable again when they reconnect, and are lost if the server is deleted.
- To search only the running container's recent output instead, give `--search-lines N` with `--grep`.

## HTTP request logs

The edge proxy records each request to a service's domains: time, method, host, path, status, duration, size, protocol and client address. It never records query strings, headers or cookies. Paths are recorded as they are, so switch request logs off if yours carry tokens. Behind another proxy, such as Cloudflare's, the client address is that proxy's.

## How long logs are kept

By default, 7 days and at most 1 GB on each server, whichever is reached first. When space runs out, the service that writes the most loses its oldest lines first. When the disk they are on is 95% full, stored logs are cut to 100 MB.

```sh
slip log-settings                                   # the limits, and what each server holds
slip log-settings --retention-days 30 --max-mb 5120
slip log-settings --http-logs off
```

In the dashboard, this is **Settings → Logs and audit**.

## Log drains

A drain posts new log lines to a URL, for another tool to keep.

```sh
slip drains add https://logs.example.com/ingest --header "Authorization: Bearer $TOKEN"
slip drains add --http --project shop https://logs.example.com/requests
slip drains                  # each drain, and what is wrong with it
slip drains test <id>        # every server posts one test line
slip drains rm <id>
```

Each request is a `POST` of up to 500 lines, as NDJSON (one object a line) or, with `--format json`, a JSON array:

```json
{"time":"2026-12-13T10:00:00.123Z","message":"{\"level\":\"error\"}","stream":"stderr","project":"shop","environment":"production","service":"web","workload":"shop-web","server":"node-1","container":"3f2a9c1b7d4e","fields":{"level":"error"}}
```

`stream` is `stdout`, `stderr` or `http`. `fields` holds the line's fields when it is a JSON object; a request's `message` is one.

- Each server posts its own lines, so drains keep working while the dashboard is down.
- Any 2xx answer counts as received. A failed request is retried. One refused with a 4xx (other than 408 and 429) is dropped after three tries.
- Up to 8 MB of lines wait in memory for an endpoint that is down; after that the oldest are dropped. They are still in the stored logs.
- A drain gets lines written after it was added.
- Use `https`. Plain `http` is only accepted for loopback and private addresses, and cloud metadata names are refused.
- `slip drains test` shows each server's status code or connection error, not what the endpoint answered.
- You can have up to 10 drains. Admins manage them, under **Settings** in the dashboard.

## Traffic

A service's **Metrics** tab starts with what its visitors get, over the last hour, 6 hours, 24 hours, 7 days or 30 days:

- how many requests came in, and how many failed (status 500 to 599)
- the typical response time, which half of the requests stayed within, and the slow one, which 95% did
- its pages, the busiest, slowest or failing first. Numbers and IDs in a path become `:id`, so `/orders/17` and `/orders/18` are one page

Click a page to see its requests in the logs. To see why one is slow, [follow its requests](/guides/following-requests/). `slip metrics` prints the totals as well.

- The pages go back as far as the request logs are kept, 7 days unless you change it.
- Requests are counted from the [request logs](#http-request-logs), with nothing to add to your app. Switching those off stops the counting.
- Only requests to the service's domains count, not those between services. Slipway's own uptime checks count too.
- **Refused** is an answer with status 400 to 499, or a visitor who left before the answer. Scanners cause many on any public address.
- Requests answered by the maintenance page do not count.
- Response times are estimates, and WebSockets have none.
- A server that has not been upgraded yet sends no counts.

## Traffic between apps

Each server also counts what your apps send each other over their private network: an app and its database, or one app and another's API. The map shows it as it happens, and an app's **Metrics** tab lists who it talks to: bytes it sent and received, and how many connections were started. "Kept open" means no new connection was needed.

- Only amounts are counted, by the server's kernel. What is in the packets is not read.
- Amounts include the headers of the packets, so they are a little more than your data.
- Visitors, cron runs and pre-deploy commands are not in it.
- It needs Linux 5.7 or later with version 2 cgroups, which Ubuntu 22.04 and Debian 12 have. Where it does not work, the tab says why.

## Metrics

Every server sends its CPU, memory, disk and network once a minute, and so does each service. Slipway keeps every minute for 7 days, and the average of each hour for 30 days.

```sh
slip metrics --project shop --range 24h web   # CPU, memory, network and requests
slip metrics --node <node-id>                 # a server instead of a service
```

The dashboard has a **Metrics** tab on each service and charts on each server's page. Charts mark each deploy and change with a dashed line and each alert with a red band. See [Activity and audit](/guides/activity-and-audit/).

## Inbox

The button next to the logo opens your inbox: what went wrong while you were away, and what still needs someone. It lists alerts of the projects you can reach, fixes waiting for your approval and, for admins, a new version of Slipway.

- The number is how many items are new to you. Everyone has their own.
- Click an item to go to the page where the trouble is. That marks it read. The dot marks it read without opening it.
- What still needs attention stays at the top until it is over, read or not.

Press `G` then `I` to open it. The alert rules below decide what reaches it. To hear about trouble without opening the dashboard, [turn on notifications](/guides/on-your-phone/) on your own devices, or add a [channel](#channels) for the team.

## Alert rules

These rules are built in and on by default:

| Rule | Fires when, unless you change it | You can change |
|---|---|---|
| `service_down` | a connected server reports the container failed or stopped for 2 minutes | duration |
| `deploy_failed` | a service's newest build or deploy failed (not counting an automatic rollback) | |
| `restart_loop` | a container restarted 3 or more times in 10 minutes | number, window |
| `node_offline` | a server has not been connected for 2 minutes | duration |
| `disk_full` | a server's disk is more than 90% full | percentage, duration |
| `clock_off` | a server's clock has been more than a minute off for 10 minutes. `sudo timedatectl set-ntp true` on the server sets it right and keeps it so | duration |
| `memory_high` | a container uses more than 90% of its memory limit | percentage, duration |
| `cpu_high` | a service uses more than 90% of its CPU for 10 minutes: of its limit, or of its server's CPUs if it has none | percentage, duration |
| `out_of_memory` | a service, or a process in it, ran out of memory in the last 30 minutes | |
| `not_answering` | a running service does not answer its health check, or was restarted for that in the last 30 minutes | |
| `error_rate` | more than 10% of a service's requests ended in a server error over 5 minutes, and at least 20 came in | percentage, window |
| `backup_failed` | the newest backup of a database, or of a service's volumes, failed | |
| `control_plane_backup` | the newest [backup of Slipway itself](/operations/control-plane-backup/) failed, or none was made for 48 hours | |

Other parts of Slipway add rules too: `cron_failed` and `cron_skipped` ([Cron jobs, shell and files](/guides/cron-and-shell/)), **Site down** and **Certificate expiring** ([Uptime and status pages](/guides/uptime-and-status-pages/)), **Restore drill failed** and **Point-in-time recovery behind** ([Backups and restores](/guides/backups-and-restores/)), **Critical hole in an image** ([Image scanning](/guides/image-scanning/)), **Secrets out of date** ([Secrets from Infisical](/guides/secret-stores/)), **Database without its second copy** ([A database that survives a lost server](/guides/database-failover/)), and **New version of Slipway** ([Upgrades](/operations/upgrades/#hear-about-new-versions)). Run `slip alerts rules` for the full list.

Slipway checks every 30 seconds. An alert is sent when it fires and again when it recovers. Switching a rule off resolves its alerts without sending anything.

```sh
slip alerts                      # what is firing, then recent resolved alerts
slip alerts rules                # the rules, their thresholds and durations
slip alerts rule restart_loop off
```

### Thresholds and durations

Admins change a rule for every project in **Settings → Alerts and email**, or:

```sh
slip alerts rule disk_full --threshold 80
slip alerts rule memory_high --threshold 85 --for 5m
slip alerts rule restart_loop --threshold 5 --for 30m   # 5 restarts within 30 minutes
slip alerts rule cpu_high --for default                  # one value back to the built-in
slip alerts rule cpu_high reset                          # everything back, and on
```

A project can have its own values, or switch a rule off, in its **Settings** tab under **Alerts**. Developers and Admins can change them:

```sh
slip alerts rules --project shop                        # what applies to shop, and why
slip alerts rule memory_high --threshold 75 --project shop
slip alerts rule deploy_failed off --project shop
slip alerts rule memory_high reset --project shop       # inherit again
```

- Each value is the project's if it has one, else the one for everyone, else the built-in one. Both pages and `slip alerts rules` say which.
- A project can switch a rule off, not on: a rule that is off for everyone stays off.
- `disk_full`, `clock_off`, `node_offline` and `update_available` are not about one project, so only Admins change them.
- A duration is how long the condition must hold before the alert is sent. An alert already firing stays until the condition ends.
- A restart loop's window is from 2 minutes to 1 hour.
- An error rate's window is from 1 minute to 1 hour. Its alert resolves at half the percentage. Services in maintenance do not alert.
- A CPU alert resolves once the service is 5 points under the threshold, so one that hovers there does not alert again and again.
- A service-down alert stays firing while its server is offline, or has not reported since `slipd` started.
- On `uptime_down`, a duration delays the alert, not the incident on a status page. `cert_expiring` takes a number of days.
- These settings are not part of `slipway.toml`. Changes are in the [audit log](/guides/activity-and-audit/).

## Channels

A channel is where alerts go. Add up to 20.

```sh
slip alerts channel add --discord https://discord.com/api/webhooks/...
slip alerts channel add --slack https://hooks.slack.com/services/...
slip alerts channel add --email ops@example.com --rules service_down,backup_failed
echo "$TELEGRAM_BOT_TOKEN" | slip alerts channel add --telegram -1001234567890
slip alerts channel add --teams https://...logic.azure.com/workflows/...
slip alerts channel add --google-chat https://chat.googleapis.com/v1/spaces/...
slip alerts channel add --mattermost https://chat.example.com/hooks/...
slip alerts channel add --ntfy https://ntfy.sh/my-topic
echo "$GOTIFY_TOKEN" | slip alerts channel add --gotify https://gotify.example.com
echo "$PUSHOVER_TOKEN" | slip alerts channel add --pushover USER_KEY
echo "$PAGERDUTY_KEY" | slip alerts channel add --pagerduty us
slip alerts channel add --webhook https://example.com/hook --name pager
slip alerts channels             # each channel and the rules it gets
slip alerts channel test 2       # send a test message
slip alerts channel rules 2 all  # or a list: service_down,deploy_failed
slip alerts channel rm 2
```

- **Discord** and **Slack** use an incoming webhook URL. Messages link to the service or server in the Control Center.
- **Microsoft Teams** uses a workflow: in the channel's menu, open **Workflows**, pick the one that posts to a channel when a webhook request is received, and copy the address it ends with. Addresses of the older Office 365 connectors no longer work.
- **Google Chat** uses a webhook of the space: **Apps & integrations → Webhooks** in its menu.
- **Mattermost** and **Rocket.Chat** use an incoming webhook, under **Integrations**.
- **Telegram** posts through a bot of yours (below).
- **ntfy** and **Gotify** send to your phone through a public server or your own. For a protected ntfy topic, add `--with-token` and give the token on standard input. A topic on a public server can be read by anyone who knows its name.
- **Pushover** sends to your phone with an application's token and your user key.
- **PagerDuty** opens an incident when an alert starts and closes it when it is over. Add the **Events API V2** integration to a service and use its key; `--pagerduty eu` is for accounts in Europe.
- **Email** goes through one SMTP server that you set once (below). A channel is a list of addresses. A resolved alert replies to the one that fired, so mail apps show them as a thread.
- **Webhook** gets a JSON body with `type` (`alert.firing`, `alert.resolved`, `alert.test` or `update.available`), `alert`, `rule_name` and `url`. Each request is signed with `X-Slipway-Signature` (an HMAC-SHA256 of the timestamp and body, with a secret Slipway shows once) and carries `X-Slipway-Timestamp`, so a receiver can refuse old requests.
- Each channel gets every rule unless you pick some with `--rules`. A channel with no list also gets rules added later.

Channels get alerts, and a message when a [new version of Slipway](/operations/upgrades/#hear-about-new-versions) is out. There is no digest email.

When a channel cannot be reached, Slipway tries again for about an hour, also after `slipd` restarts. Another channel that got the message does not get it twice. If the trouble is over before the message got through, you get one that says when it started and that it is resolved. The channel list shows the last error.

### Telegram

1. In Telegram, message [@BotFather](https://t.me/BotFather), send `/newbot`, and copy the token it gives.
2. Add the bot to the group or channel that should get alerts. In a channel, make it an administrator so it can post.
3. Send a message there, then open `https://api.telegram.org/bot<token>/getUpdates`. The `chat.id` in the answer is the chat ID; for groups and channels it is negative. A public channel's `@name` works too.
4. Add the channel in **Alerts → Channels**, or with the command above, and use **Send test**.

Slipway keeps the token encrypted and never shows it again. If it leaks, `/revoke` it with BotFather and add the channel again. slipd needs to reach `api.telegram.org`.

### SMTP

```sh
echo "$SMTP_PASSWORD" | slip alerts smtp set --host smtp.example.com --from alerts@example.com \
  --port 587 --security starttls --user alerts
slip alerts smtp test you@example.com
slip alerts smtp                 # show it
slip alerts smtp rm              # forget it; email channels fail until one is set again
```

`--security` is `starttls` (the default), `tls` or `none`. With `--user`, the password is read from standard input. In the Control Center, SMTP is under Settings.

In the dashboard, **Alerts** lists what is firing, the channels and the rules.

## Learn more

- [ADR-051: Stored logs, request logs and log drains](/adr/0051-stored-logs/)
- [ADR-014: Observability](/adr/0014-observability/)
- [ADR-023: Slack and email alerts](/adr/0023-slack-and-email-alerts/)
- [ADR-054: Telegram alerts and tunable thresholds](/adr/0054-telegram-and-alert-thresholds/)
- [ADR-082: More alert channels](/adr/0082-more-alert-channels/)

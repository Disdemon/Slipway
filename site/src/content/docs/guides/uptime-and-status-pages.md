---
title: Uptime and status pages
description: Check your domains from outside, add your own checks, run probes elsewhere, and publish status pages and incidents.
sidebar: { order: 14 }
---

Every public domain a service serves is checked from outside. In the Control Center, **Uptime** lists the checks with their daily bars, and has the status pages, incidents and probes.

## Automatic domain checks

- Each domain gets an HTTPS check of `https://<domain>/`. Preview domains are not checked.
- A check records the status code, the response time and when the certificate expires.
- It runs every minute by default, from 30 seconds to an hour.
- Servers check the domains they do not serve themselves, because a server cannot see its own network fail. On a one-server install, that server checks its own domains and says so.
- You can change a domain's check, or turn it off, but not point it at another host. It goes when the domain goes.
- A domain behind a [password](/guides/domains-and-https/#redirects-passwords-and-headers) answers its check with 401, which counts as up, as does a domain that redirects to one. The check then shows the domain answers, not that the app behind it does. A check you set an expected status on goes by that instead.

```sh
slip uptime                                   # every check and its status
slip uptime show 4                            # where a check ran from, and its uptime
slip uptime set --path /healthz 4             # check a domain on its health endpoint
slip uptime set --disable 4
```

## Your own checks

Add HTTP, keyword and TCP checks for addresses Slipway does not host:

```sh
slip uptime add --name docs https://docs.example.com/
slip uptime add --keyword "Welcome" --expect 200 https://docs.example.com/
slip uptime add --interval 60 --timeout 10 db.example.com:5432    # host:port is a TCP check
slip uptime rm 7                                                  # only checks you added
```

A check has no password to sign in with. For an address behind basic auth, set `--expect 401`, or it counts as down.

Targets must be public. A check refuses loopback, private, link-local and CGNAT addresses, so it cannot probe your servers' own networks.

## When a check is down

- A place is failing a check when its last two runs failed.
- A check is **down** when more than half of the places that ran it recently are failing. With two places, both must fail. With one, that one.
- Slipway then fires the **Site down** alert to your channels and opens an incident. When the check recovers, the incident is resolved. **Certificate expiring** fires 14 days before a certificate expires.
- For a domain's check, the alert names the service, so the [AI investigation](/guides/ai/) can start.

See [Logs, metrics and alerts](/guides/logs-metrics-alerts/) for channels.

## Probes

A probe runs your checks from a machine outside your servers. It closes the gap where a one-server install cannot see its own network fail.

```sh
slip probes create fra-1        # prints the probe's token, once
slip probes                     # list the probes
slip probes rm fra-1            # its token stops working
```

Then run the printed command on a machine elsewhere:

```sh
SLIP_PROBE_TOKEN=slpp_... slip --server https://slipway.example.com probe
```

A probe's token only reports results and receives the checks to run. It cannot read or change anything else.

## Status pages

Make and edit status pages in the dashboard, under Uptime. Each page has:

- a title and an address on the dashboard (`/status/<slug>`), and optionally its own domain;
- a logo, an accent colour, and groups of the checks you pick, which the page names its own way.

A page shows each component's status, 90 daily bars and uptime, open incidents and those of the last 14 days. It never shows a check's target or errors. It is plain HTML with no script, refreshes every minute and has a JSON copy at `status.json`.

A page's own domain is served by slipd. A page goes down with slipd, so point a probe at it.

```sh
slip status-pages               # the pages and their addresses
```

## Incidents

Slipway opens an incident when a check goes down. Admins can post updates, and write incidents of their own, such as maintenance:

```sh
slip incidents                  # open incidents, and those of the last 90 days
slip incidents open --page 1 --title "Database upgrade" --impact maintenance --message "Back by 10:00 UTC"
slip incidents update --status resolved --message "Done" 12
```

`--impact` is `minor`, `major` or `maintenance`. Statuses are `investigating`, `identified`, `monitoring` and `resolved`.

## Who can do what

- Anyone who can see a project sees its checks.
- Developers and above, in the project, add and change checks.
- Admins manage probes, status pages and incidents.

Results are kept 7 days, and the daily totals 90.

## Learn more

- [ADR-041: Uptime checks and status pages](/adr/0041-uptime/)
- [ADR-014: Observability](/adr/0014-observability/)

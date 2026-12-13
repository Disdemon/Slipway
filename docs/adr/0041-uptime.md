# ADR-041: Uptime checks and status pages

**Status:** Accepted

## Context

The spec lists "uptime checks run from outside; public status pages" for v1
observability. Slipway already watches containers from the inside (ADR-014).
A service can be running and healthy while its users can't reach it:
- DNS points elsewhere;
- the certificate expired;
- the server's network is down.

Only a check from outside sees that.

- **Coolify** and **Dokploy** have no uptime checks. Their users run Uptime
  Kuma beside them.
- **Railway** has none either. It points users at Better Stack or
  Instatus for status pages.

Running a separate monitor means adding every domain to it by hand, and
keeping it in step as domains change.

## Decision

**Where checks run: the other servers, and probes.**
- Each server checks the domains it does not serve itself. A server that
  serves a domain cannot see its own network fail.
- On a one-server install, that server checks its own domains. It says so
  ("serves it") in the check's detail.
- A **probe** runs every check from a machine outside the cluster:
  `slip probe`, or the `ghcr.io/disdemon/slip-probe` image.
  - It authenticates with its own token (`slpp_…`, stored as a SHA-256
    hash), not an API token.
  - It calls `POST /api/v1/uptime/probe` every 15 seconds. The call sends
    the results so far, and the answer lists the checks to run.
- Servers make the same exchange over the agent's gRPC connection
  (`rpc Uptime`).
- Checks are not in the signed desired state. They change often, and
  carry nothing a node acts on.

**What is checked.**
- Every public domain of a service gets an automatic HTTPS check of
  `https://<domain>/` (previews excluded). The check records:
  - the status code;
  - the response time;
  - when the certificate expires.
- People can change its path, the status it must answer, its interval, or
  turn it off. They can't point it at another host, and it goes when the
  domain goes.
- People add their own checks: HTTP, keyword (the page contains a text)
  and TCP, including addresses Slipway doesn't host.
- Checks run every minute by default, from 30 seconds to an hour.
- Targets must be public. A check refuses loopback, private, link-local and
  CGNAT addresses, both when it is saved and when it connects, after DNS.
  So a check can't be used to probe the servers' own networks.

**When a check is down.**
- A place is *failing* a check when its last two runs failed.
- A check is down when more than half of the places that ran it recently
  are failing. With two places, both must fail; with one, that one.
- slipd decides this every 30 seconds. Each decision adds the time since
  the last one to the day's up or down seconds.
- Raw results are kept 7 days. The days are kept 90.

**What happens when it goes down.**
- A new alert rule, **Site down** (`uptime_down`), fires to the existing
  channels (ADR-014, ADR-023).
- For a domain's check, the alert names the service, so it can start the
  AI investigation (ADR-039).
- A second rule, **Certificate expiring** (`cert_expiring`), fires 14 days
  before a certificate expires.
- Slipway opens an incident ("<name> is down", investigating). When the
  check recovers, Slipway resolves it with "Recovered after …".
- Admins can post updates to it, and write incidents of their own, such as
  maintenance, on a status page.

**Status pages.**
- There can be many pages. Each has:
  - a title and address (`/status/<slug>` on the dashboard);
  - an optional own domain;
  - a logo, an accent colour, and groups of checks, which the page names
    its own way.
- slipd renders a page as plain HTML with no script. It refreshes every
  minute and has a JSON copy at `status.json`.
- A page shows:
  - each component's status;
  - 90 daily bars and its uptime;
  - open incidents, and those of the last 14 days.
- A page never shows a check's target or errors. Updates Slipway wrote
  are reworded for the public.
- A page's own domain is sent to every server in the desired state
  (`status_domains`). The server that runs the dashboard routes it to slipd,
  and Caddy gets its certificate.
- slipd answers on a page's domain with only that page and its JSON. The
  dashboard, the API and `/mcp` are not found there.
- A page's domain can't be a service's domain or the dashboard's, and the
  other way round.

**Who can do what.**
- Anyone who can see a project sees its checks.
- Developers and up, in the project, add and change checks.
- Admins manage probes, status pages and incidents.
- Every change is in the audit log. Probe exchanges are not: they happen
  every 15 seconds, and change nothing anyone made.

## Consequences

- Every domain is monitored the moment it is added, with no second tool.
- A one-server install with no probe checks itself. It catches an
  expired certificate, a broken DNS record or a crashed app, but not its own
  network failing. The dashboard explains that a probe closes the gap.
- Probes hold a token that only reports results and receives check targets.
  A stolen probe token can't read or change anything else.
- slipd answers status pages itself. A page goes down with slipd: run
  slipd's server apart from the apps, or point a probe at the page.
- Slipway doesn't page anyone on call. Alerts go to the existing
  channels.

# ADR-053: Per-domain rules and maintenance mode

- **Status:** Accepted
- **Date:** 2026-12-13

## Context

The edge proxy (ADR-005) could only send a domain's requests to its service.
People also need it to redirect (www to the apex, moved paths), to put a
password in front of a site that has none, to set response headers, and to
show a page while a service is being worked on. The user chose:

- Redirects (301, 302, 307, 308), HTTP basic auth and response headers (add,
  set, remove), for each domain of a service, set in the service's Domains
  tab and in `slipway.toml`.
- Basic auth passwords are stored hashed and never shown or exported again.
- A maintenance switch for each service: a 503 page in Slipway's look with
  the user's title and message, a `Retry-After` header and an optional list
  of addresses that still reach the app. It works while the containers are
  down, and uptime checks and alerts treat it as expected.

## Decision

### Where they live

Rules belong to a domain (`service_domains.rules`, with password hashes in
`service_domains.auth`), maintenance mode to a service
(`services.maintenance`). Neither is part of the service's spec: changing
one deploys nothing, records a configuration change (on the timeline,
ADR-043) and sends the nodes that serve the domain a new desired state.

A change to a service that says nothing about a domain's rules keeps them,
so `--domain`, a template or a Compose stack does not drop a password.
Removing the domain removes its rules. A preview (ADR-009) takes the basic
auth users and headers of all the service's domains, so it is as closed as the
most closed of them, and keeps following them: a change to the base's rules
rewrites the open previews' in the same transaction. Of a user or header two
domains share, the first domain's counts. Redirects name hosts, so they are
not copied. A base service left with no domain leaves its previews as they
were.

### Uptime checks behind a password

The automatic check of a domain (ADR-041) has no password, so a 401 counts as
up for a protected domain, and for one that redirects to it. slipd decides
this as results arrive, so servers and probes need nothing new. Such a check
no longer sees whether the app is up, which the dashboard and CLI say. A check
with an expected status goes by that.

### What the proxy does

A route's requests go through, in order: the maintenance page, the response
headers, the redirects, the password, then the service.

- **Redirects** match the path, without regard to case: one path, everything
  under one (`/blog/*`) or everything. A target ending in `/*` carries the
  rest of the path, and the query goes along. Redirects answer before the
  password, so a visitor is not asked for one only to be sent elsewhere. A
  redirect back to the same place is refused.
- **Basic auth** uses Caddy's `http_basic` with bcrypt hashes and its hash
  cache, so a page's requests do not each pay for bcrypt. The
  `Authorization` header is removed before the request reaches the service.
  A protected domain whose users have no password lets nobody in.
- **Headers** are changed as the response is written, so a rule also wins
  over what the app sent. A domain has one rule for each header name.
  Headers the proxy itself manages (such as `Content-Length`) are refused.
- Braces in a value or a target are escaped: none of them can read the
  proxy's environment or files through Caddy's placeholders.

A rule change reloads Caddy, as a domain change does. Blue/green switches still
do not (ADR-005): the upstreams are looked up as before.

### Maintenance mode

The proxy answers with a static page it holds in its configuration, so it
needs no container and no slipd: status 503, `Retry-After` (10 minutes
unless set), `Cache-Control: no-store`, and a page with the title and
message that follows the visitor's light or dark setting (ADR-047). A
domain with maintenance mode or a redirect has a route even when nothing
serves it, including before a service's first build.

Allowed addresses and CIDR ranges skip the page and go on to the rest of the
route. They are compared with the address the connection comes from.

Turning maintenance on stops the service's domain checks (ADR-041), resolves
their incidents, shows "Under maintenance" on status pages, and resolves
its "service down" and "site down" alerts without a recovery message. When
it is turned off, check results from before that moment, plus a few seconds
for the proxies to hear of it, are not counted, since they saw the page.

### Passwords

A password is hashed with bcrypt in slipd as it arrives. Only the hash is
stored and sent to agents; the API says whether a user has a password and
nothing more, and the audit log never holds one. A change that names a user
without a password keeps theirs.

`slipway.toml` (ADR-020) names the users of a domain, never their passwords:

```toml
[services.web.domain_rules."example.com"]
redirects = [{ from = "/old", to = "/new", status = 301 }]
basic_auth = ["ada"]
set_headers = { X-Frame-Options = "DENY" }
remove_headers = ["Server"]
```

A domain's table replaces its rules, so an empty table removes them; a
domain without a table keeps what it has. A user the file adds cannot sign
in until a password is set in the dashboard, and `slip up` says so.

`slip eject` writes the rules into the `Caddyfile` and leaves the passwords
out, secrets asked for or not: `.env` gets an empty variable for each user's
hash, and until it is filled in the compose file passes a hash no password
matches.

Maintenance mode is not in `slipway.toml`: it is a switch for now, not part
of what a project is, and applying a file must not turn a page off or on.

### Older agents

An agent says in `WatchDesiredStateRequest` that it applies these rules.
slipd refuses to add a password or turn maintenance on while a server that
serves the domain runs an agent that does not. Should such an agent meet one
anyway, after a downgrade or a move, the protected or maintained domain is
left out of its routes: a closed door rather than an open one. Redirects and
headers are ignored by it until it is upgraded.

## Consequences

- Docker's port proxy connects to Caddy from a network's gateway for visitors
  whose address it hides: over IPv6 to an IPv4-only network, and from the
  server itself. The agent reads the gateways of the proxy's networks and
  never lets them past the page, whatever the allowlist holds; if it can read
  none, the allowlist lets nobody in. Refusing private ranges instead would
  miss custom Docker address pools and block a VPN's real clients.
- The allowlist sees the address that connects. Behind Cloudflare's proxy,
  or any other proxy, that is the proxy's, so the list cannot pick out a
  visitor there. Through a Cloudflare tunnel it can ([ADR-087](0087-cloudflare.md)).
- A server that is offline applies a change when it next hears from slipd;
  until then it serves as before. That includes turning maintenance on.
- A reload can refuse the odd request made in its last milliseconds (ADR-005);
  rule changes are as rare as domain changes.
- A service published on its own host port (`ports`) is reached past the
  proxy: neither rules nor maintenance mode cover it.

## Alternatives considered

- **A maintenance container** serving the page: it needs an image, memory on
  every server and a deploy to change its text, and cannot cover a server
  that is short of resources.
- **Rules in the service spec:** every change would be a deploy, and a
  rollback would bring back an old password.
- **A password for each service rather than each domain:** a public domain
  and a private one of one app are a common pair.

# ADR-008: Control Center, sign-in and live events

- **Status:** Accepted
- **Date:** 2026-12-09

## Context

Slices 1 to 5 gave Slipway servers, services, domains, safe deploys and
builds from git, all driven by the `slip` CLI. The spec's first core system is
the Control Center: an overview of every server, project, service and domain
with live status, a page per service with its history, and a ⌘K palette. Its
acceptance test: from login, find any resource in under three keystrokes and
see why a service is unhealthy without leaving its page.

Until now the HTTP API had no authentication, so slipd kept it on loopback. A
dashboard is only useful if people can reach it, so this slice adds sign-in.
The choices made with the user:

- **One owner account and API tokens.** Teams, roles and single sign-on come
  later, but the tables are shaped for them.
- **See and operate.** The dashboard shows everything and can redeploy, roll
  back, build and edit environment variables. Creating services stays in
  `slip run` for now.
- **Server-sent events** carry live status, to the dashboard and to
  `slip ps --watch`.

## Decision

### Accounts

Users live in Postgres (`users`: email, argon2id password hash, role). The only
role for now is `owner`, which can do everything.

There are two ways to make the first account, both only while there is none:

- `slipd admin create --email you@example.com` on the control plane's host,
  which reads the password from the terminal or standard input.
- The dashboard's setup page, which asks for a **setup code**. slipd makes a new
  random code each time it starts without an account and prints it to its log
  only. Whoever can read slipd's log can claim the server; whoever can merely
  reach the page cannot.

`slipd admin password --email ...` resets a password from the host, for a
locked-out owner, and ends that user's sessions and tokens.

Passwords are hashed with argon2id (64 MiB, 3 passes, 4 lanes, 16-byte salt)
in the PHC string format, so the parameters can grow later. A password must be
at least 12 characters. Failed sign-ins are limited per address and per email
(10 in 15 minutes, then 429).

### Sessions (the dashboard)

Signing in sets `slipway_session`: 32 random bytes, `HttpOnly`,
`SameSite=Strict`, `Path=/`, and `Secure` when the request came over HTTPS
(directly, or through a proxy that says so in `X-Forwarded-Proto`). Postgres
stores only the SHA-256 of the cookie value. A session lasts 30 days, and ends
after 7 days unused.

Requests that change something (any method but GET, HEAD and OPTIONS) with a
session cookie must also:

- carry `X-Slipway-Request: 1`. A browser sends a custom header cross-site
  only after a CORS preflight, which slipd never approves, and
- if they carry `Origin`, name slipd's own host.

Together with `SameSite=Strict` this stops cross-site request forgery without
a token to keep in step.

### API tokens (the CLI and automation)

`slip login` asks for the email and password and exchanges them for an API
token (`POST /api/v1/auth/tokens`), saved with the server's URL in
`slip`'s config file (mode 0600). Requests carry it as
`Authorization: Bearer slp_...`. Tokens are 32 random bytes, stored as their
SHA-256, shown once, and listed and revoked with `slip tokens` or in the
dashboard. A token acts as the user who made it. `SLIP_TOKEN` overrides the
saved token, for CI.

Every `/api/v1` route needs a session or a token, except `version`, the
sign-in, setup and session routes. The GitHub webhook route keeps its HMAC
check instead.

With sign-in in place slipd may listen on any address. Passwords and tokens
must not cross a network in the clear, so slipd takes `--tls-cert` and
`--tls-key`, or runs behind a proxy that terminates HTTPS. It logs a warning
when it listens beyond loopback without either.

### Live events

`GET /api/v1/events` is a server-sent events stream for a signed-in user. An
event says what changed, not the new state:

```
event: change
data: {"kind":"service","project":"shop","service":"web"}
```

Kinds are `node`, `project`, `service`, `deploy` and `build`. The client
fetches what it shows again. This keeps one source of truth, the REST
API, and makes a missed event harmless: on reconnect the client fetches
everything. slipd sends a comment every 25 seconds so proxies keep the
stream open, and merges a burst of changes to one service into one event
within 200 ms.

Events come from the control plane, where it changes state or hears a
report: services and projects saved or removed, deploys and builds started
and settled, a build's log growing, a workload's status changing, and a server
connecting, leaving or being marked as a builder. Unchanged reports send
nothing.

### Operating from the dashboard

Two API routes make the dashboard's actions safe to call without sending a
whole spec back:

- `PUT .../services/{name}/env` replaces only the environment variables,
  keeping everything else about the service. It makes a deploy like any other
  change.
- `POST .../services/{name}/redeploy` starts a new deploy of the current spec,
  with fresh containers and the same health check. It is the dashboard's
  restart. A service built from git redeploys its current image; building again
  is `POST .../builds`.

The CLI gets `slip env`, `slip env set` and `slip env unset`, and
`slip redeploy`.

### The dashboard

The React app in `web/` builds into `internal/webui/dist`, which slipd embeds
and serves at `/`, with any path that is not a file falling back to
`index.html`. Hashed assets are cached for a year, `index.html` never. Every
page carries a strict Content Security Policy (`default-src 'self'`, no inline
script, `frame-ancestors 'none'`). A slipd built without the dashboard serves
a page that says how to build it.

## Consequences

- The README's quick start gains one step: make the owner account, then
  `slip login`.
- Any request without a session or token now gets 401. Scripts must use a
  token.
- There is still one kind of user. An audit log of who did what, roles and SSO
  build on the `users` table later.
- Environment variables are shown to the owner in the dashboard. They are
  stored unencrypted in Postgres, like git tokens (ADR-007); secrets at rest
  are their own change.
- The dashboard cannot show container logs yet, because agents do not ship
  them. "Why is it unhealthy" draws on the workload status, the failed
  deploy's reason and the failed build's log.

## Alternatives considered

- **Keep the API on loopback and reach it over an SSH tunnel.** No accounts to
  build, but the dashboard could not be shared or opened from a phone.
- **CSRF tokens.** They work, but must be fetched and kept in step with the
  session. A custom header with `SameSite=Strict` gives the same protection
  for an API that never answers CORS preflights.
- **Events that carry the new state.** Fewer requests, but every change would
  need a second, matching serializer, and a missed event would leave the page
  wrong until reload.
- **WebSockets.** Two-way, which the dashboard does not need. Server-sent
  events reconnect on their own and pass through ordinary HTTP proxies.

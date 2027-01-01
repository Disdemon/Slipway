# ADR-087: Cloudflare: visitors' addresses, the cache and a tunnel

- **Status:** Accepted
- **Date:** 2026-12-23

## Context

DokForge sets DNS records at Cloudflare and can send a domain through its proxy
(ADR-044). Beyond that, a domain behind Cloudflare worked worse than one that
was not:

- Logs and apps saw Cloudflare's address instead of the visitor's.
- Cloudflare kept files for up to two hours, so a deploy could leave visitors
  with the old ones.
- A server still needed ports 80 and 443 open to the internet. One at home,
  behind a router, could not serve at all.

## Decision

### Visitors' addresses

Cloudflare sends the visitor's address in the `CF-Connecting-IP` header. The
usual advice is to trust it when the connection comes from Cloudflare's
addresses. **That is not proof.** Anyone can rent a Worker there, which
connects from those same addresses and sends whatever header its owner likes.

So DokForge separates knowing from trusting:

| How the request came | Logs, and what apps are told | Maintenance allowlist |
| --- | --- | --- |
| Straight to the server | The connection's address | The connection's address |
| A domain through Cloudflare's proxy | The header, if the connection comes from Cloudflare | The connection's address: never the header |
| Through the tunnel | The header | The header |

The header only counts on a domain that is set to go through the proxy. On any
other it is ignored, whoever sends it. Cloudflare's address ranges are part of
DokForge, not fetched: a list that decides who is believed should change with a
release, not by itself. An address missing from it costs an accurate log line
and nothing else.

A domain's owner can also set the switch without a Cloudflare token, for
records they keep themselves.

The dashboard's own sign-in limits keep counting by connection, or by the
header when it came through the tunnel.

### The cache

**After each deploy, DokForge clears what Cloudflare kept of the domain.** It
clears by host name, which every Cloudflare plan has, and nothing else of the
zone. It does so twice: when the deploy finishes, and again a minute later, as
the containers before it may still answer their last requests in between.

What a domain was last cleared for is stored: the deploys of the services that
answer it, and its rules. A rollback, a domain that moved to another service, a
path's own service and a restart of dokd are then all the same case.

Cloudflare allows few clearings a minute, so domains of one zone go together.
There is a button for clearing by hand, and a switch per domain that keeps
Cloudflare from storing anything: the proxy then adds
`Cloudflare-CDN-Cache-Control: no-store` to its answers.

Files a visitor's own browser kept cannot be cleared from anywhere. That is up
to the app's own headers.

### The tunnel

**A server can use a tunnel instead of open ports.** The agent runs
`cloudflared`, which connects out to Cloudflare; visitors come in through that
connection. It is one switch on the server's page. DokForge makes the tunnel
through the API, starts it, waits until Cloudflare says it is connected and only
then moves the domains over. Turning it off goes the other way round.

- **DokForge decides what the tunnel leads to, not Cloudflare.** The tunnel is
  configured on the server, and leads to one place: the edge proxy. Someone with
  access to the Cloudflare account can cut it, or send it requests for other
  names, which get a 404. They cannot point it at the server's other ports.
- **It has its own network**, with only the edge proxy on it. Apps cannot reach
  it, and it cannot reach them.
- **The proxy answers it on a separate, unpublished port.** Only there is the
  header believed, and only from the tunnel's network, which nobody outside can
  send from. That is why an allowlist works through it.
- **Domains, redirects, passwords, paths and sleeping apps work as ever**: the
  same rules serve both.
- **The dashboard and status pages** come through it too, if they are on that
  server and their domain is in the account.

A domain moves to a tunnel when every server it points at has one. It then
points at one that is connected, and at another within minutes if that one goes
away. If some have a tunnel and some do not, it points at those that do not.

Certificates for visitors are Cloudflare's then. DokForge stops asking for its
own ten minutes after a domain has moved, when nobody's resolver still knows the
old address. Without open ports, asking would only fail.

A tunnel belongs to one Cloudflare account, and only domains of that account can
use it.

### Permissions

The token needs `Zone:Read` and `DNS:Edit`, as before. Clearing the cache also
needs `Cache Purge:Purge`, and the tunnel `Cloudflare Tunnel:Edit`. Neither is
required: without one, the rest works, and the domain or the server says which
permission to add.

## Consequences

- With a domain behind the proxy, a visitor's address in the logs is right for
  visitors and can be forged by somebody who goes to the trouble. The docs say
  so. Apps get it in `X-Forwarded-For`, and should not use it alone to let
  anyone in.
- Cloudflare can read what goes through its proxy or tunnel, as it ends the
  encryption there. The tunnel is off unless somebody turns it on.
- Cloudflare's free certificate covers `example.com` and `app.example.com` but
  not `a.b.example.com`. Such a name does not move to a tunnel by itself, as
  that would break it, but does once its proxy switch is on. The dashboard says
  so at the domain.
- A server that joins others over the mesh still needs its WireGuard port
  reachable by at least one side. The tunnel is for visitors only.
- A database's public port does not go through the tunnel.
- The container's image is pinned and changes with DokForge's releases.

## Alternatives considered

- **Trusting Cloudflare's addresses everywhere**, as most guides do: it opens
  every allowlist to anyone with a Worker.
- **Authenticated Origin Pulls**, where Cloudflare shows a certificate: the
  shared one has the same hole, and one's own needs setting up per zone. The
  tunnel gives the same proof without it.
- **Configuring the tunnel at Cloudflare**, as its dashboard suggests: every
  domain would then be written in two places, and whoever has the account could
  lead the tunnel to anything the container can reach.
- **One tunnel for all servers**: Cloudflare would pick a server for each
  request, also one that does not run the app.
- **Clearing the whole zone**: it would also empty the cache of sites that have
  nothing to do with DokForge.
- **Other tunnels**: possible later. The proxy's side of it does not know who is
  at the other end, beyond one header's name.

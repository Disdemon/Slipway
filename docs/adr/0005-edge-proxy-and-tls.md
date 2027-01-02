# ADR-005: Edge proxy, domains and automatic HTTPS

- **Status:** Accepted
- **Date:** 2026-12-09

## Context

Until now a service was reachable only through host ports it published itself.
The spec calls for Caddy on every ingress node, configured by the agent through
its admin API, with automatic HTTPS, HTTP/3 and custom domains. This ADR covers
a single node's edge. Routing across nodes needs the WireGuard mesh and comes
with it.

## Decision

### One Caddy per node, run by the agent

Every node is an ingress node for now. The agent runs Caddy as a container
named `dokforge-proxy`, using an image pinned in the agent (`caddy:2.11.9` since ADR-088;
`--proxy-image` overrides it):

- It publishes 80/tcp, 443/tcp and 443/udp (HTTP/3) on the host.
- Certificates and ACME accounts live in the volume `dokforge-proxy-data`,
  which is never deleted, so a recreated proxy keeps its certificates.
- It is labelled `dokforge.proxy=<node-id>` rather than `dokforge.workload`, so
  the workload reconciler never touches it.
- It is replaced only when its own settings (image, ports) change, the same
  way workloads are (ADR-003).

Because the proxy owns them, host ports 80 and 443 are **reserved**: dokd
refuses a service that publishes either, and points to domains instead.

### Configuration through a private admin socket

Caddy's admin API listens on a Unix socket in a directory the agent owns
(`<agent-data>/proxy`, mode 0700), bind-mounted into the container. Only the
agent (and root) can reach it. Containers cannot, which matters, because a
workload that could reach the admin API could take over every domain on the
node. A TCP admin port would be reachable from containers on the same network.

The agent renders the whole Caddy configuration as JSON from its desired
state. It writes the configuration to `caddy.json` in that directory, which
Caddy loads when it starts, so a restarted proxy serves the right routes even
while the control plane is down. It then loads the configuration through
`POST /load` whenever it changes. Caddy swaps configurations without dropping
connections.

A load is a full restart of Caddy's apps, whatever changed: on Linux the new
servers bind new `SO_REUSEPORT` sockets on 80 and 443, and the old servers close
theirs once the new ones run. Open connections finish on the old servers, but
the kernel resets the connections still waiting in a closed socket's accept
queue, and a client then fails in the middle of its TLS handshake. Patching
one route through the admin API restarts everything the same way. So the
agent sets `net.ipv4.tcp_migrate_req=1` in the proxy container's network
namespace, which makes the kernel move those connections to the new socket
(Linux 5.14 and later; on an older kernel the proxy runs without it).
`TestProxyReloadKeepsConnections` hammers a real Caddy with new connections
while it reloads, and the chaos test checks the setting.

A second race hits HTTP/1.1 only. Go's `net/http` closes a connection without
an answer when it reads the request after `Shutdown` began, and Caddy's old
servers accept connections until then. Caddy 2.10 calls `Shutdown` as soon as
the new servers run. Nothing in its configuration makes the old servers stop
accepting first: `shutdown_delay` applies only when a listener closes for
good, and even then the old servers keep accepting during the delay. So a
client that connected in the last milliseconds before a reload can get an
empty reply: two or three requests per reload under the test's load. HTTP/2,
which browsers and curl use, shuts down gracefully, and its clients retry
what was refused. The only cure is not to reload, so the agent reloads Caddy
only when the domains or certificates change, and not when the containers
behind a domain change.

### Switches without a reload

A route does not name its containers. It names a lookup:
`dynamic_upstreams` of type `a` for `<workload>.upstreams.dokforge.`, at the
route's port, refreshed every second, with a resolver at
`unix//run/dokforge/dns.sock`. The agent answers on that socket, in the
directory it already shares with Caddy for the admin socket. The answer is
the address of each container that `Proxy.Serving` names, on a network the
proxy shares with it, plus the mesh addresses of replicas on other nodes
(ADR-034). Only containers that passed their health check are named, as
before, so health-gating is unchanged. The configuration, and so a reload,
changes only when a domain, a certificate or the ACME address changes. It
also changes when a domain gets its first healthy container or loses its
last one (it answers 404 meanwhile), and when a service goes from one
container to several.

Go's resolver, which Caddy uses, treats a Unix socket as a datagram
connection and sends queries without a length prefix. The agent's resolver
answers both that and the TCP framing.

A rollout's switch (ADR-006) changes the answer and then waits 1.5 seconds,
because Caddy keeps an answer for 1 second. After that no new request goes
to the old container, which then stops. A request already sent there
finishes during its stop timeout, as before.

The trade-offs:

- **Switch latency.** Each start-first rollout takes 1.5 seconds longer,
  and traffic moves within a second of the switch instead of at once.
- **The agent in the path.** Caddy asks the agent about each route once a
  second while it has traffic. When the agent cannot answer, as while it
  restarts or upgrades, the lookup fails and Caddy falls back to the static
  upstreams the route also lists: the workloads' network aliases, which
  Docker resolves. Without a rollout in progress, the alias names the one
  container serving. Each fallback logs an error in Caddy's log.
- **Replicas.** A route with more than one place to go is balanced as
  before (round-robin, 5 seconds of retries). Caddy forgets a dynamic
  upstream's failures once no request is using it, so a dead replica gets
  skipped by retries rather than left out for 30 seconds when traffic is
  light. A replica's mesh address must use the route's port, as dokd
  makes them.
- **Domain and certificate changes still reload.** Adding, removing or
  re-certifying a domain on a busy node can still drop a few HTTP/1.1
  requests across the node. These changes are rare, and someone made them
  on purpose.

`TestProxyReloadKeepsConnections` runs the switches under its load and
counts every failure, HTTP/1.1 included. It also checks that no switch
reloads Caddy. Its domain-change phases count every failure except that
HTTP/1.1 one, which they report.

### Reaching containers

The agent creates a Docker bridge network, `dokforge`, and attaches every
workload to it under its workload name (`<project>-<service>`). Containers
created before this change are attached on the next pass, without a restart.
Caddy, on the same network, reaches the containers that serve each workload
at the addresses the agent gives it (see above). If the agent does not
answer, Caddy falls back to `<workload>:<port>` through Docker's DNS.

### Domains

A service has a list of domains, each with the container port it routes to
(port 80 if not given). Domains are unique across the cluster: a second service
cannot claim one. They are ordinary host names. Wildcards need a DNS-01
challenge and wait for DNS provider integration (v1). Changing a service's
domains changes only the proxy configuration; its container is not replaced.

dokd puts the routes for the services placed on a node into that node's
signed desired state, alongside its workloads.

### TLS

Caddy's automatic HTTPS does the work. It gets and renews certificates from
Let's Encrypt over HTTP-01 or TLS-ALPN-01, and redirects HTTP to HTTPS.
`dokd --acme-email` gives the CA a contact address and, as Caddy itself does
when it has one, adds ZeroSSL as a fallback CA. That policy covers only public
names. Names under `.localhost` get certificates from Caddy's local CA, which
is useful for development and tests. Renewal happens on the node, so it
continues while the control plane is offline. A changed `--acme-email`
reaches a node with its next desired-state change.

### Status

The agent reports whether the proxy runs, and the last error if not, with its
workload status. `dok nodes` shows it.

## Consequences

**Good**

- `dok run --domain app.example.com` is enough for a service on HTTPS, with
  certificates renewed on the node.
- Route changes never restart containers, and a proxy restart keeps working
  without dokd.
- A workload cannot rewrite the proxy's configuration.

**Costs**

- The domain's DNS must point at the node the service runs on. If the service
  moves to another node, its traffic stops until DNS follows. The mesh slice
  lets any ingress node route to any service and removes this.
- The spec's "DNS verification" of custom domains is not done yet. It needs
  each node's public address, which comes with the mesh. Until then a
  misconfigured domain shows up as a certificate error in Caddy's logs.
- Ports 80 and 443 on every node now belong to DokForge. A host that already
  runs a web server must stop it before it joins.
- Certificate status per domain is not reported yet.
- Caddy depends on the agent's resolver to follow switches. Without it,
  Caddy falls back to Docker's names. A domain or certificate change still
  reloads Caddy and can drop a few HTTP/1.1 requests (see above).

## Alternatives considered

- **Traefik or caddy-docker-proxy reading container labels through the Docker
  socket:** both put the Docker socket, which is root on the host, inside an
  internet-facing container. The agent already has the full picture.
- **Caddy with host networking:** the admin API would sit on the host's
  loopback, but Caddy could no longer resolve containers by name, and the agent
  would have to track container IP addresses.
- **Moving a stable Docker network alias to the serving container:** Docker
  sets aliases only when a container joins a network. Moving one means
  disconnecting the container, which cuts its connections.
- **Patching one route through the admin API:** Caddy turns every change
  into a full reload.
- **Alternating listen addresses, with a NAT rule in the proxy's network
  namespace that moves new connections to the new servers before the old ones
  shut down:** this would fix domain changes too. It needs iptables or nft
  on the host, and it works against automatic HTTPS, which assumes fixed
  ports.
- **A Caddy build with an upstream source module that asks the agent over
  HTTP:** it is no longer the stock image, and it does what the `a` source
  already does.
- **Rendering a Caddyfile:** the JSON configuration is what the admin API
  takes. A Caddyfile only adds a conversion step that can fail.

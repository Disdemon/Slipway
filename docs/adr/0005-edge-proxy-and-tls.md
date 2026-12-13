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
named `slipway-proxy`, using an image pinned in the agent (`caddy:2.10.2`;
`--proxy-image` overrides it):

- It publishes 80/tcp, 443/tcp and 443/udp (HTTP/3) on the host.
- Certificates and ACME accounts live in the volume `slipway-proxy-data`,
  which is never deleted, so a recreated proxy keeps its certificates.
- It is labelled `slipway.proxy=<node-id>` rather than `slipway.workload`, so
  the workload reconciler never touches it.
- It is replaced only when its own settings (image, ports) change, the same
  way workloads are (ADR-003).

Because the proxy owns them, host ports 80 and 443 are **reserved**: slipd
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

One race remains for HTTP/1.1 only: Go's `net/http` closes a connection without
an answer when it reads the request after `Shutdown` began, and the old servers
accept connections until then. A client that connected in the last
milliseconds before a reload can get an empty reply. HTTP/2, which browsers and
curl use, shuts down gracefully, and its clients retry what was refused.

### Reaching containers

The agent creates a Docker bridge network, `slipway`, and attaches every
workload to it under its workload name (`<project>-<service>`). Containers
created before this change are attached on the next pass, without a restart.
Caddy, on the same network, proxies to `<workload>:<port>` through Docker's
DNS. A container being replaced shares the name with its successor for a
moment, so requests keep landing on one or the other.

### Domains

A service has a list of domains, each with the container port it routes to
(port 80 if not given). Domains are unique across the cluster: a second service
cannot claim one. They are ordinary host names. Wildcards need a DNS-01
challenge and wait for DNS provider integration (v1). Changing a service's
domains changes only the proxy configuration; its container is not replaced.

slipd puts the routes for the services placed on a node into that node's
signed desired state, alongside its workloads.

### TLS

Caddy's automatic HTTPS does the work. It gets and renews certificates from
Let's Encrypt over HTTP-01 or TLS-ALPN-01, and redirects HTTP to HTTPS.
`slipd --acme-email` gives the CA a contact address and, as Caddy itself does
when it has one, adds ZeroSSL as a fallback CA. That policy covers only public
names. Names under `.localhost` get certificates from Caddy's local CA, which
is useful for development and tests. Renewal happens on the node, so it
continues while the control plane is offline. A changed `--acme-email`
reaches a node with its next desired-state change.

### Status

The agent reports whether the proxy runs, and the last error if not, with its
workload status. `slip nodes` shows it.

## Consequences

**Good**

- `slip run --domain app.example.com` is enough for a service on HTTPS, with
  certificates renewed on the node.
- Route changes never restart containers, and a proxy restart keeps working
  without slipd.
- A workload cannot rewrite the proxy's configuration.

**Costs**

- The domain's DNS must point at the node the service runs on. If the service
  moves to another node, its traffic stops until DNS follows. The mesh slice
  lets any ingress node route to any service and removes this.
- The spec's "DNS verification" of custom domains is not done yet. It needs
  each node's public address, which comes with the mesh. Until then a
  misconfigured domain shows up as a certificate error in Caddy's logs.
- Ports 80 and 443 on every node now belong to Slipway. A host that already
  runs a web server must stop it before it joins.
- Certificate status per domain is not reported yet.

## Alternatives considered

- **Traefik or caddy-docker-proxy reading container labels through the Docker
  socket:** both put the Docker socket, which is root on the host, inside an
  internet-facing container. The agent already has the full picture.
- **Caddy with host networking:** the admin API would sit on the host's
  loopback, but Caddy could no longer resolve containers by name, and the agent
  would have to track container IP addresses.
- **Rendering a Caddyfile:** the JSON configuration is what the admin API
  takes. A Caddyfile only adds a conversion step that can fail.

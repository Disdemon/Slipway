# ADR-034: Replicas

**Status:** Accepted

## Context

Until now a service ran as one container on one server (ADR-004). That
caps it at one server's CPU, and when that server goes down, so does the
service until someone moves it. Our competitors offer more:

- **Dokploy** runs services on Docker Swarm, which can run several
  replicas, but its users have to set up Swarm and its overlay network.
- **Coolify** runs one container per app. Its Swarm support is marked
  experimental.
- **Railway and Render** run several instances behind their own load
  balancer, which a self-hosted platform does not have.

Slipway already has what replicas need: a WireGuard mesh between servers
with private environment networks (ADR-016), an edge proxy on every server
(ADR-005) and health-gated deploys (ADR-006).

## Decision

**A count, 1 to 20.** A service has `replicas`, set with `slip scale`, the
Replicas setting in the dashboard, `replicas` in slipway.toml (ADR-020) or
Compose's `deploy.replicas` (ADR-019). Scaling is audited as
`service.scale`. Environment copies and previews start with one replica.
ADR-086 has the number follow how busy the
service is.

**What can have replicas.** A service with volumes cannot: replicas on
different servers cannot share them, and Slipway does not pretend they
can. Neither can a database: it runs as one container (ADR-012). Scaling
those is refused with what to do instead (keep the data in a managed
database or S3). A service that publishes host ports runs at most one
replica on each server, by the same rule as any two services (ADR-004).

**Placement.** Replica 1 stays where the service always was
(`services.node_id`); replicas 2 to N are rows in `service_replicas`, and a
`placements` view lists them all. Each replica goes on a server without
one, the least loaded first; only when there are more replicas than
servers do two share one. Pins, builders and port clashes apply to each
replica as to any service. Every change runs in the store's placement
transaction, so two changes cannot pick the same slot.

**Each replica is a workload.** Replica N of `shop-web` runs as
`shop-web-rN`, a workload of its own in its server's signed desired state.
The agent needs nothing new to run, probe, report, restart or prune it.
Its metrics are kept by that name; the service's graph sums them.

**Every server running a replica serves the domains.** The desired state
of each server lists, on the domain's route, its own replicas and the
mesh addresses of the replicas elsewhere. The agent gives Caddy their
addresses when it looks the route up, so a replica that moves or deploys
does not reload Caddy (ADR-005). Caddy balances across them round-robin, skips one that cannot be reached for 30 seconds and retries
another within 5 seconds. A replica that has not passed its health check
gets no traffic. The domain's DNS should list every server with a
replica: `slip scale` and the dashboard say which.

To reach replicas on other servers, the proxy joins each environment's
network at a fixed address, the last in the subnet, and the agent routes
the environment's subnets on other servers through that network inside
the proxy's network namespace. Its requests then come from an address on
the environment's network, which the mesh firewall already allows to the
same environment on other servers (ADR-016); nothing else gains access.

**Certificates across servers.** With several A records, the certificate
authority's HTTP challenge can reach any of the servers. The proxy that
did not start the challenge passes it to the other servers' proxies, one
after another, marked with a header so it is not passed on again. TLS-ALPN
challenges cannot be passed on, so they are off for these domains.

**Internal names.** `web.shop.internal` answers with every replica's mesh
address. On a server with a replica, Docker's own DNS answers with the
local one.

**Rolling deploys.** A deploy reaches the replicas in order. Slipd holds
a replica (a `hold` flag on its workload) while any replica before it, on
a connected server, does not yet run the new spec; a held replica keeps
its running container. Each report that changes a replicated service's
state tells the other replicas' servers, so the next one starts at once.
The deploy succeeds when every replica on a connected server runs the new
spec; if any replica fails its health check, the whole deploy fails and
the automatic rollback (ADR-006) returns every replica to the last good
spec. A replica on a server that is offline does not hold up the others;
it catches up when the server returns.

**Failover.** Every 15 seconds slipd looks for servers that have not been
connected for two minutes (counted from slipd's own start if it has not
seen them since). Their replicas, the first included, move to other
servers, and the moves are logged. When a server returns, replicas that
share a server spread back onto it. A service without replicas still
waits for its server, as before: moving it would start a second copy if
the server was only cut off.

## Consequences

- A stateless service can survive a server failure with no one acting,
  and use more than one server's CPU.
- Requests between servers go over WireGuard: a little more latency for
  the share of requests that cross servers.
- The proxy's routes into the mesh need `nsenter` and `ip` on the host
  (both in util-linux and iproute2 on Ubuntu and Debian). Without them,
  each server serves only its own replicas.
- Logs and the shell open the first replica. Per-replica logs come later.
- A server cut off from slipd but still serving keeps its replicas
  running while their copies start elsewhere, so there may briefly be
  more than N. That is the safe side for stateless services.
- Cron jobs, builds and backups run once per service, not per replica.

## Alternatives considered

- **Docker Swarm.** Its overlay network and scheduler would replace the
  mesh, placement and agent Slipway already has, and bring its own
  failure modes.
- **One server serves the domain and forwards to the rest.** Simpler DNS,
  but that server stays a single point of failure, which is what replicas
  are for.
- **A shared volume (NFS) so services with volumes can have replicas.**
  Most apps that write to a volume are not safe with two writers. Refusing
  is clearer.
- **Updating all replicas at once.** Faster, but a bad deploy takes the
  whole service down instead of one replica, until it rolls back.

# ADR-111: Apps do not reach the cloud's metadata, and only a builder writes to its registry

**Status:** Accepted

## Context

Writing the brief for an outside security test turned up two ways for one broken part to
reach further than it should.

- Most clouds answer a server's questions about itself at `169.254.169.254`, without a
  password. On some, a server with a role gets keys to the cloud account there. Nothing
  stopped a container from asking, so an app with a hole that makes it fetch addresses
  could hand those keys out. Builds could ask too, and they run code from a repository.
- A builder's registry ([ADR-017](0017-registry.md)) took any certificate of the cluster,
  for writing as well as reading. A server that was broken into could replace an image
  that other servers run next.

## Decision

**Metadata is refused.** The first rules of the mesh's forward chain
([ADR-016](0016-mesh.md)) refuse TCP from apps' networks, and from Docker's default bridge
where BuildKit runs, to `169.254.0.0/16`, to Alibaba Cloud's `100.100.100.200`
and to Azure's `168.63.129.16`, where Azure talks to the server's own agent.

- Refused with a reset, not dropped. Cloud SDKs look there when they find no other keys,
  and would wait for an answer that never comes.
- Port 53 stays open: on Google Cloud and Azure one of these is the server's DNS resolver.
- `DOK_AGENT_CLOUD_METADATA=on` allows it for one server, for apps that sign in as the
  server on purpose.
- Containers on networks that DokForge did not make are left alone, as another platform on
  the same server may need the address.

**The registry has two sides.** A builder runs the registry twice over the same images.
`dokforge-registry` on port 5443 has the registry's own read-only mode on and its volume
mounted read-only; other servers pull from it, as before. `dokforge-registry-push` on port
5445 takes writes, for the builder's pushes and its retention. The firewall opens 5443 to
the tunnel and not 5445, which is reached only from the builder itself. Both still want a
certificate from the cluster.

## Consequences

- An app that relied on the server's role stops getting keys when its server's agent is
  upgraded, until the setting is on. The changelog says so.
- A server off the mesh has no such firewall, so its containers still reach the address.
  Metadata over IPv6 is not covered: apps' networks have only IPv4.
- A builder runs one more small container. Its images are stored once.
- The first pass after the upgrade replaces the registry container, so a deployment
  that fetches its image in those seconds can fail and has to be started again.
- A server that was broken into can still read every image in every registry. Closing that
  needs a sign-in per server and per project.

## Alternatives considered

- **Refusing every container on the server.** Simpler, but it reaches into containers that
  are not DokForge's.
- **A setting in the dashboard.** Few apps need this, and those on Amazon's cloud mostly.
  It can come if people ask.
- **Users and passwords in the registry.** Its built-in sign-in is all or nothing: whoever
  may read may write.
- **A token service that signs what each server may do.** The registry supports it, and it
  would also limit reading. It is a service to write and keep safe, where the read-only
  mode is there already.

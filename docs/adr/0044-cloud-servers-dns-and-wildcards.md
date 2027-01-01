# ADR-044: Cloud servers, DNS records and wildcard certificates

**Status:** Accepted

## Context

Adding a server meant renting one by hand, then pasting a join command into
it. Every domain meant a trip to the DNS provider, and every move or new
replica meant another. Preview environments needed a `*.preview` record and
per-host certificates, one Let's Encrypt order per preview.

- **Coolify** and **Dokploy** take an existing server over SSH; neither
  makes one or touches DNS.
- **Railway** owns its machines and gives each service a domain on its own
  zone; custom domains still need a CNAME by hand.
- **Coolify** can use wildcard certificates, but through a Traefik
  configuration the user writes.

## Decision

### Cloud servers

**Hetzner and DigitalOcean, with a saved API token each.** They are the
providers self-hosters use most, and both have simple, stable APIs.
- The admin saves a token in Settings (`slip cloud token set`). slipd checks
  it with a read call first, and keeps it sealed like every secret
  (ADR-027).
- **Create server** picks a region, a size with its monthly price and an
  image (Ubuntu 24.04 or 22.04, or Debian 12, the systems the installer
  supports).
- slipd makes a one-use join token and passes the installer's join command
  as the server's user data (cloud-init). The server installs Docker and
  slip-agent, and joins; it needs no SSH key and no open port.
- The `cloud_servers` row records the join token, so enrollment links the
  new node to it. A server that has not joined after 20 minutes is marked
  failed, with a note that it still costs money.
- Slipway refuses to make servers when agents dial a private or localhost
  address, which a server elsewhere could not reach.

**Create, join and delete.** Removing a node that Slipway made also destroys
it at the provider.
- Its services move first, as for any removed node. slipd destroys the
  server once every moved service runs on another server, or after 15
  minutes at most.
- **Keep it running** (`slip nodes remove --keep`) forgets the server
  instead.
- A server that never joined is destroyed from its card.
- Servers added by hand are never touched at a provider.

> **Changed by [ADR-131](0131-data-outlives-what-it-was-made-for.md)
> (2026-12-31).** "Its services move first" was not true of a service with
> files: those do not move by themselves, and the 15 minutes ran out with the
> only copy still on the server. Removing a server is now refused while it has
> such files, unless each is named, and only a server without any is destroyed
> by time. The same ADR says what happens when a record below is changed or
> deleted at Cloudflare.

### DNS records

**Every domain, through a Cloudflare token.** With a token that has Zone:Read
and DNS:Edit:
- every domain in a zone the token sees gets A and AAAA records to the
  public addresses of the servers that serve it: its service's server and
  its replicas';
- removing a domain deletes its records; moves and replicas update them;
- addresses come from the cloud server, or else from the public IP the node
  dials the mesh from (ADR-016). A node with neither has no records, and
  says so.

**Slipway changes only the records it created.**
- `dns_records` lists them, and each carries the comment "Managed by
  Slipway".
- A name that already has an A, AAAA or CNAME record Slipway did not create
  is reported as a conflict and left alone.
- Records stay pointing at the last known servers while a service waits for
  a server, rather than vanishing.

**DNS-only by default, with a per-domain proxy switch.** Cloudflare's proxy
hides the server's address, but changes TLS and WebSockets in ways people
should choose. The switch is on the service's settings and in
`slipway.toml` (`proxied = [...]`). It changes no deploy.

A loop keeps the records in step: every 5 minutes, and a few seconds after
any change that touches servers or domains.

### Wildcard certificates

**slipd issues them and ships them to servers.** The edge proxy stays the
stock Caddy image, which has no Cloudflare DNS module.
- slipd orders from Let's Encrypt (or `--acme-directory`) with the DNS-01
  challenge. It sets the TXT record through the Cloudflare token, waits until
  public resolvers see it, then removes it.
- The ACME account key and every certificate key are sealed in the database.
- Certificates renew 30 days before they expire. A failure is retried an
  hour later, and a certificate that is still valid keeps being used.
- A preview domain in a Cloudflare zone gets its `*.domain` on its own. Admins
  add others, such as `*.apps.example.com`.
- A node's desired state carries only the certificates that cover its
  routes. The agent loads them into Caddy (`load_pem`) and skips automatic
  certificates for those hosts. Desired state and caddy.json are written
  0600.
- A wildcard covers one label, as TLS does. Single domains keep their own
  certificate from each server's Caddy.

## Consequences

- A new server is two clicks and a few minutes, and DNS follows services
  without anyone editing records.
- Previews share one certificate per domain, which avoids Let's Encrypt's
  rate limits.
- Certificate keys now travel in desired state. They are signed with it,
  sent over the agents' mutual TLS, and stored root-only on the node.
- DNS automation covers Cloudflare only. Other DNS hosts still need records
  set by hand; the status shows "Not in Cloudflare".
- What else Cloudflare does for a domain, and records that lead to a tunnel, are
  in [ADR-087](0087-cloudflare.md).
- A provider token can create servers that cost money, so only admins can
  set one or create servers, and every action is audited.

## Alternatives considered

- **SSH into an existing server** (Coolify, Dokploy): it is how hand-added
  servers already join; it does not make one.
- **Terraform or a provider SDK:** heavy to ship, for a few calls each.
- **Every DNS provider through a library such as lego:** a large dependency
  for providers nobody asked for. Cloudflare covers most self-hosters; more
  can be added behind the same loop.
- **Caddy with a DNS module building wildcards on each server:** a custom
  Caddy image to build, sign and update, and the Cloudflare token copied to
  every server.
- **Delete VMs at once on removal:** the services would be down until they
  started elsewhere.

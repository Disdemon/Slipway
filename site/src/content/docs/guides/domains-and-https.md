---
title: Domains and HTTPS
description: Serve a service at a domain with automatic HTTPS, and let Slipway manage DNS records and wildcard certificates through Cloudflare.
sidebar: { order: 7 }
---

## The edge proxy

Every server runs Caddy as its edge proxy, on ports 80 and 443. For this reason a service cannot publish host port 80 or 443. Use a domain instead.

Give a service a domain with `--domain`:

```sh
slip run --name app --image nginx:1.27 --domain app.example.com
slip run --name api --image you/api:1 --domain api.example.com:3000   # container port 3000
```

`--domain` is `HOST` or `HOST:CONTAINER_PORT`, and the port defaults to 80. You can repeat it. Slipway gets a certificate for each domain and redirects HTTP to HTTPS. Changing only the domains does not redeploy the container. A domain belongs to one service in the whole cluster.

## Point DNS at the server

Point each domain's DNS at the server that runs the service. `slip ps` shows which one. A service on several servers needs a record for each, as `slip scale` tells you. See [Servers and scaling](/guides/servers-and-scaling/).

Or let Slipway do it, as described below.

Certificates come from Let's Encrypt, over the HTTP challenge, and renew on the server, so they keep renewing while slipd is down. Give the certificate authority a contact address:

```sh
slipd --acme-email you@example.com
```

With a contact address, ZeroSSL is added as a fallback authority.

## Local development

Names under `.localhost` get certificates from Caddy's own authority, so no DNS is needed:

```sh
slip run --name app --image nginx:1.27 --domain app.localhost
curl -k https://app.localhost/
```

## DNS records through Cloudflare

With a Cloudflare API token, every domain in a zone the token can edit gets A and AAAA records to the servers that serve it. Records follow services as they move or scale, and a removed domain's records are deleted.

```sh
echo "$CF_TOKEN" | slip dns token set     # needs Zone:Read and DNS:Edit
slip dns                                   # what Slipway did for each domain
slip dns token rm                          # forget the token; records stay at Cloudflare
```

- Slipway changes only records it created, each with the comment "Managed by Slipway". A name that already has a record Slipway did not make is reported as a conflict and left alone.
- Records are DNS-only by default. Each domain has a switch for Cloudflare's proxy, in the service's settings and in `slipway.toml` (`proxied = [...]`).
- A server with no known public address gets no records, and the status says so.
- Other DNS hosts need records set by hand. The status shows "Not in Cloudflare".

## Wildcard certificates

A wildcard covers one label, such as `*.apps.example.com`. slipd orders it from Let's Encrypt with a DNS challenge through your Cloudflare token, renews it 30 days before it expires, and sends it to the servers that need it. Other domains keep their own certificates.

```sh
slip certs                              # certificates and when they expire
slip certs add '*.apps.example.com'     # needs slip dns token set
slip certs renew '*.apps.example.com'   # issue it again now
slip certs rm '*.apps.example.com'      # names under it get their own certificates
```

A [preview](/guides/previews/) domain in a Cloudflare zone gets its wildcard on its own, which avoids one certificate order per preview.

## Learn more

- [ADR-005: Edge proxy and TLS](/adr/0005-edge-proxy-and-tls/)
- [ADR-044: Cloud servers, DNS records and wildcard certificates](/adr/0044-cloud-servers-dns-and-wildcards/)
- [ADR-034: Replicas](/adr/0034-replicas/)

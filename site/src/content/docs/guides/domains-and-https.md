---
title: Domains and HTTPS
description: Serve a service at a domain with automatic HTTPS, and let Slipway manage DNS records and wildcard certificates through Cloudflare.
sidebar: { order: 7 }
---

## The edge proxy

Every server runs Caddy as its edge proxy, on ports 80 and 443. For this reason a service cannot publish host port 80 or 443. Use a domain instead.

In the dashboard, open the service and choose **Domains**, then **Add domain**. Give the domain and the port your app listens on. The same tab changes the port or removes the domain.

From the command line, give a service a domain with `--domain`:

```sh
slip run --name app --image nginx:1.27 --domain app.example.com
slip run --name api --image you/api:1 --domain api.example.com:3000   # container port 3000
```

`--domain` is `HOST` or `HOST:CONTAINER_PORT`, and the port defaults to 80. You can repeat it. Slipway gets a certificate for each domain and redirects HTTP to HTTPS. Changing only the domains does not redeploy the container. A domain belongs to one service in the whole cluster.

## No domain of your own?

An app you create gets a free address by itself. For one you have, choose **Free address** when you add a domain. Slipway fills in a name such as `web-default.203-0-113-7.sslip.io`, which holds your server's public IP address. It works without any DNS setup, and gets HTTPS like any other domain.

- [sslip.io](https://sslip.io) is a public DNS service that Slipway does not run. Use a domain of your own for anything people rely on.
- The address belongs to one server. If the service moves to another server, remove the address and add a new one.
- With several servers, deploy the service first, so Slipway knows which server's address to use.
- Slipway offers no address for a server whose public IP address it does not know, such as one behind a home router.

## A domain for the dashboard

The dashboard opens at the address you installed Slipway with. To open it at a domain of your own, an Owner goes to **Settings → Address**, enters one such as `slip.example.com` and chooses **Add domain**.

- If the domain is in a Cloudflare zone that Slipway [knows](#dns-records-through-cloudflare), its DNS is set by itself. Otherwise the page shows the record to add.
- Slipway looks every few seconds whether the domain leads to it, and says what is missing. Once it does, the domain gets its certificate and becomes the **main address**: links in emails, webhooks and invitations use it from then on.
- Every other address keeps working, and the one from the installation always does. You cannot lock yourself out.
- Some home routers do not let a server reach its own public address. If the domain works in your browser but the page does not see it, choose **Use anyway**.

At a new address everybody signs in again. A [passkey](/guides/teams-and-access/) works only at the address it was made at, so add another one there. If you sign in with Google, GitHub or another provider, add the new callback address at the provider. **Settings → Team** shows it.

```sh
slip address                         # the addresses, and whether each works
slip address add slip.example.com
slip address main slip.example.com   # also one that Slipway cannot reach itself
slip address rm slip.example.com
```

## Several apps on one domain

A domain belongs to one app, which answers everything by default. Send some of
its paths to other apps, or to another port of the same app, in the app's
**Domains** tab under **Paths, redirects, password and headers**, or in
`slipway.toml`:

```toml
[services.web]
image = "you/web:1"
domains = ["shop.example.com:3000"]

[services.web.domain_rules."shop.example.com"]
paths = [
  { path = "/api", service = "api", port = 8080 },
  { path = "/docs", service = "docs", port = 80, strip = true },
  { path = "/metrics", port = 9090 },
]
```

- `/api` takes `/api` itself and everything under it, such as `/api/users`, but
  not `/apiary`. Capitals make no difference. If two paths match, the longer one
  wins.
- An app gets the address as the visitor typed it. With `strip`, or **Send
  without /docs** in the dashboard, it gets `/docs/start` as `/start`.
- Leave out `service` for another port of the domain's own app.
- Both apps must be in the same environment. They may run on different servers.
- The domain's redirects, password and headers apply to its paths too. An app's
  [maintenance mode](#maintenance-mode) shows its page at its paths only.
- Visitors to a path whose app was deleted or is down get an error with status 503.
- An app that a path leads to does not [sleep](/guides/servers-and-scaling/#sleep-when-nobody-visits), as nothing
  would wake it. It has no uptime check of its own either, so give it a
  [health check](/guides/deploying/#health-gated-deploys).

Saving paths does not deploy anything. Servers need an agent of this version or
newer; Slipway refuses paths on an older one.

## Redirects, passwords and headers

Each domain can have its own rules, edited in the service's **Domains** tab or
in `slipway.toml`. They change only what the edge proxy does: nothing is
deployed again.

```toml
[services.web]
image = "nginx:1.27"
domains = ["example.com", "www.example.com"]

# Send www to the apex, keeping the path and query.
[services.web.domain_rules."www.example.com"]
redirects = [{ to = "https://example.com/*" }]

[services.web.domain_rules."example.com"]
redirects = [
  { from = "/old", to = "/new", status = 302 },
  { from = "/blog/*", to = "https://blog.example.com/*" },
]
basic_auth = ["ada"]
set_headers = { X-Frame-Options = "DENY" }
add_headers = { Link = "</style.css>; rel=preload" }
remove_headers = ["Server"]
```

A domain's table replaces its rules, so an empty table removes them. A domain
without a table keeps what it has.

**Redirects.** `from` is a path such as `/old`, everything under one such as
`/blog/*`, or `/*`, which is the default. `to` is a path on the same domain or
a URL. End `to` in `/*` to carry over the rest of the path. `status` is 301
(the default), 302, 307 or 308. Redirects answer before the password.

**Passwords.** Visitors sign in with HTTP basic auth. Set each user's password
in the Domains tab: `slipway.toml` names users only, and a user without a
password cannot sign in. Passwords are stored hashed, and are never shown or
exported again. The `Authorization` header is not passed on to your app.

**Headers.** `set` replaces a header of the response, `add` adds another value,
and `remove` drops it, also for headers your app sent. A domain takes one rule
for each header name.

The domain's [uptime check](/guides/uptime-and-status-pages/) counts the 401 as
up, so it no longer shows whether the app behind the password is. A check you
add of such an address needs `--expect 401`.

A [preview](/guides/previews/) gets the passwords and headers of all the
service's domains, so it asks for a password if any of them does. Open previews
follow as soon as you change them. Where two domains have a user of the same
name, the password of the first domain by name counts.

## Maintenance mode

Turn on maintenance mode in the service's Domains tab, or with the CLI:

```sh
slip service maintenance on web
slip service maintenance on --title "Upgrading" --message "Back at noon." --retry-after 2h --allow 203.0.113.7 web
slip service maintenance off web
```

Every domain of the service then answers with a page, status 503 and a
`Retry-After` header, instead of reaching the app. It works while the
containers are down, so you can stop, move or restore them behind it.

- The title, message, wait and allowlist are kept while it is off.
- `--allow` takes IP addresses and CIDR ranges that still reach the app, so you
  can test it. The server compares them with the address that connects. For a
  domain behind Cloudflare's proxy or another proxy that is the proxy's, so the
  list lets nobody in there. Through a [tunnel](#visitors-through-a-cloudflare-tunnel)
  it works.
- On a default Docker install, visitors over IPv6 reach the proxy from Docker's
  own address on the server, as do requests from the server itself. That
  address never matches the list, so they get the page, even if you listed
  their address or a range holding Docker's. Test over IPv4 from another
  machine.
- Uptime checks and alerts treat maintenance as expected: nobody is paged, and
  status pages show "Under maintenance".
- Ports published on the server with `ports` do not go through the proxy, so
  they stay reachable.

Passwords and maintenance mode need agents from a release that has them. slipd
refuses to turn them on for a service on an older server: upgrade it first.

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

In **Settings → Cloud and DNS**, **Open Cloudflare** leads to the page where you make the token, with the permissions filled in. Cloudflare's page cannot fill in the one for tunnels, so add that one yourself if you want tunnels. Then paste the token. When you add a domain to an app, Slipway suggests one in your zones.

```sh
echo "$CF_TOKEN" | slip dns token set     # needs Zone:Read and DNS:Edit, see below
slip dns                                   # what Slipway did for each domain
slip dns check                             # look again now, after you changed something there
slip dns token rm                          # forget the token; records stay at Cloudflare
```

- Slipway changes only records it created, each with the comment "Managed by Slipway". A name that already has a record Slipway did not make is reported as a conflict and left alone.
- Records are DNS-only by default. Each domain has a switch for Cloudflare's proxy, in the service's Domains tab and in `slipway.toml` (`proxied = [...]`).
- A server with no known public address gets no records, and the status says so.
- Slipway looks at its records every 5 minutes. One that was deleted at Cloudflare is made again. One that somebody changed there is left alone, and the domain says so: delete it there, and Slipway sets its own again.
- Other DNS hosts need records set by hand. The status shows "Not in Cloudflare".

The token's permissions, made at Cloudflare under **My Profile → API Tokens**:

| Permission | For |
| --- | --- |
| `Zone:Read` and `DNS:Edit` on your zones | Records and wildcard certificates |
| `Cache Purge:Purge` on your zones | Clearing stored files after a deploy |
| `Cloudflare Tunnel:Edit` on your account | Tunnels |

The last two are optional. Without one, the rest works, and the dashboard says what is missing where you need it. You can add a permission to a token at Cloudflare later: choose **Check again** afterwards, and Slipway sees it.

## Domains behind Cloudflare's proxy

Tick **Visitors come through Cloudflare** at a domain in the service's Domains tab. Cloudflare then stands between visitors and your server, and keeps copies of your files to answer faster.

- **Old files after a deploy.** Slipway clears what Cloudflare stored of a domain when a deploy finishes, and again a minute later. It needs `Cache Purge:Purge`. **Clear stored files** does it by hand, as does `slip dns clear <project> <domain>`. Files a visitor's own browser kept are up to your app's `Cache-Control` headers.
- **Storing nothing.** Untick **It may store files**, or list the domain under `no_cache = [...]` in `slipway.toml`.
- **Who the visitor is.** Logs, and the `X-Forwarded-For` header your app gets, name the visitor and not Cloudflare. Somebody who tries hard can forge that address, so your app should not let anyone in by it alone.
- **A record you set yourself.** Tick the box too if you point a domain at Cloudflare's proxy by hand. Slipway then knows where to look for the visitor's address.

## Visitors through a Cloudflare tunnel

A server can connect to Cloudflare by itself and let its visitors in that way. You can then close its ports for them, and it can stand behind a home router.

1. Save a token with `Zone:Read`, `DNS:Edit` and `Cloudflare Tunnel:Edit` in **Settings → Cloud and DNS**.
2. Open the server's page and choose **Use a tunnel**, or run `slip nodes tunnel <node-id>`.

Slipway makes the tunnel, starts it, and moves the domains over once it is connected. Only domains in the same Cloudflare account can use it, and the page lists those that are still reached directly. When there are none, you can close ports 80 and 443. The dashboard's own domain and your status pages move too, if they are on that server. If you once made a record for one by hand, the page lists it: delete that record at Cloudflare, and Slipway makes the new one within a minute.

- Cloudflare can read everything that goes through it, passwords included, as with its proxy.
- Its free certificate covers `example.com` and `app.example.com`, but not `a.b.example.com`. Such a name does not move, unless you tick **Visitors come through Cloudflare** at it, for which you need a certificate for it at Cloudflare.
- A service on several servers uses the tunnels only when each of them has one.
- The server must be allowed to open connections to the internet on port 7844.
- [Public databases](/guides/databases/) and the connections between servers do not go through it.

To turn it off, open ports 80 and 443 again, then choose **Turn off** or run `slip nodes tunnel --off <node-id>`. The domains move back to the server's address, and the tunnel is deleted.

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

- [ADR-133: The dashboard's own address](/adr/0133-the-dashboards-own-address/)
- [ADR-005: Edge proxy and TLS](/adr/0005-edge-proxy-and-tls/)
- [ADR-053: Per-domain rules and maintenance mode](/adr/0053-domain-rules-and-maintenance/)
- [ADR-044: Cloud servers, DNS records and wildcard certificates](/adr/0044-cloud-servers-dns-and-wildcards/)
- [ADR-034: Replicas](/adr/0034-replicas/)

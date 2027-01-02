# ADR-036: Public database access

**Status:** Accepted

## Context

A database DokForge runs is private to its environment (ADR-012): services
there reach it by name over the mesh, and nothing else can. That is the
right default, but people also need to reach a database from outside: a
GUI client such as TablePlus or DBeaver, a migration run from a laptop, an
app or analytics tool hosted somewhere else. Until now the only way was
an SSH tunnel into the server and `docker exec`.

- **Railway** gives a database a TCP proxy: a public host and a port it
  picks, with the database's password as the only lock.
- **Coolify** has a "Make it publicly available" switch per database, on a
  port the user types, with optional TLS for some engines.
- **Dokploy** publishes a database on an external port the user types.

None of them limits who may connect, and a typed port can clash with
something else on the server.

## Decision

**Databases only.** Managed Postgres, MySQL, MariaDB, MongoDB and Redis
can be opened. Other services keep publishing host ports in their spec,
as before.

**DokForge picks the port.** Opening a database picks the lowest port from
20000–29999 that no other database has and nothing on its server binds.
The port is unique across the whole cluster, so it stays the same when the
database moves to another server (ADR-034 moves a stopped server's work).
It is published on IPv4 only (`0.0.0.0`), because the allowlist is an
iptables rule. Changing the allowlist keeps the port; closing it frees the
port, and opening it again may pick another one.

**An optional allowlist.** The port is open to any address unless an Admin
lists IPv4 addresses or networks (up to 32). The server's firewall then
drops new connections from everyone else: the mesh's `DOKFORGE-FWD` chain
(ADR-016), jumped to from `DOCKER-USER`, gets a `RETURN` for each allowed
network and a `DROP` for the rest, matched on the port the connection was
sent to before Docker rewrote it (`--ctorigdstport`), ahead of the rule
that hands published ports to Docker. The control plane sends each server
the public ports of the databases placed on it, with their allowlists, in
its mesh plan. With no allowlist the database's password is the lock, as
on Railway; the dashboard says so in amber.

**The database's own TLS, with a certificate DokForge makes.** Opening a
database makes a self-signed ECDSA certificate for it, good for ten years,
named after its private host name. The private key is sealed with the
project's key like the database's passwords (ADR-027). The container gets
both in `DOKFORGE_TLS_CERT` and `DOKFORGE_TLS_KEY`, and a start command that
writes them to files its server user can read and starts the engine with
TLS on beside plain connections:

| Engine | TLS | Public port leads to |
|---|---|---|
| Postgres | `ssl=on` with the files | 5432 |
| MySQL, MariaDB | `--ssl-cert`, `--ssl-key` | 3306 |
| MongoDB | `--tlsMode allowTLS`, the certificate as its own CA, client certificates not required | 27017 |
| Redis | `--tls-port 6380`, client certificates not required | 6380 |

Services in the environment keep connecting as before, without TLS. TLS is
on only while the port is open, so opening and closing restart the
database; nothing changes for the databases nobody opens. The certificate
is kept when the port is closed, so clients that trust it keep working
when it is opened again. `sslmode=require` and its equivalents work as is;
clients that check the server trust the certificate as the CA (download it
from the Database tab or `dok db public --cert-out`). It names the
private host, not the server's address, so clients that also check the
host name must skip that check (`tlsAllowInvalidHostnames` for MongoDB).

**Where to connect.** The address shown is the server's public address in
the mesh (the WireGuard endpoint it reports, ADR-016), with the port. The
API, CLI and dashboard show a connection URL with the password left as
`PASSWORD`, and name the secret holding it, so the password is never sent
to show the URL. MongoDB's URL uses `directConnection=true`: the replica
set names its one member by its private name, which only the environment
resolves.

**Admins only, and audited.** Opening a database to the internet is an
Admin's call (Developers ship apps but do not open them). It is
`PUT /api/v1/projects/{project}/services/{name}/public` with
`{"enabled": true, "allow": [...]}`, audited as `database.public`;
`dok db public on|off [--allow ...] <name>` in the CLI; and the Public
access section of the Database tab. Environment copies and previews never
inherit a public port, and a preview's databases cannot be opened.

## Consequences

- A database GUI or an outside app connects in a minute, encrypted, without
  SSH, and an allowlist keeps the port closed to everyone else.
- Opening and closing the port restart the database briefly; changing only
  the allowlist does not, since it is a firewall rule.
- The allowlist relies on the mesh firewall, which every server DokForge
  manages runs (ADR-016). IPv6 clients cannot connect.
- The certificate's private key is in the container's environment, as the
  passwords already are; anyone who can `docker inspect` on the server can
  read both.
- A service whose spec binds a host port in 20000–29999 on the same server
  as an open database is refused, as for any host-port clash.
- CI starts each engine the way an open one runs and connects to it over
  TLS, trusting the certificate, and in plain text
  (`TestPublicTLSInDocker`).

## Alternatives considered

- **A shared port behind a TLS proxy (SNI routing).** One port for every
  database, routed by host name. Postgres only speaks TLS after its own
  handshake (until Postgres 17's direct TLS), MySQL likewise, and Redis
  and MongoDB clients do not all send SNI; it would need a proxy per
  protocol.
- **A port the user types.** Easy to clash with something else on the
  server, and lost when the database moves to a server where it is taken.
- **An allowlist required.** Safest, but awkward for laptops and CI whose
  addresses change; it stays optional with a warning.
- **TLS required on the public port.** Every engine but Redis serves TLS
  and plain on one port, so requiring TLS outside would mean requiring it
  inside too, and some older clients and GUIs need extra setup.
- **Any service's TCP port.** Game servers or MQTT can already publish
  host ports in their spec; the connection URL, certificate and TLS are
  what databases need.

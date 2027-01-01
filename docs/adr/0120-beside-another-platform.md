# ADR-120: Beside another platform

**Status:** Accepted, extended by [ADR-124](0124-removing-the-other-platform.md) and
[ADR-137](0137-moving-an-app-over.md)

## Context

Whoever comes from Dokploy or Coolify usually has one server. DokForge's edge proxy needs ports 80
and 443, their proxy has them, and so the installer stopped: moving in
([ADR-104](0104-moving-in.md)) took a second machine, and databases had to be opened to the
internet for the copy. Most people try something new on the server they have, or not at all.

## Decision

**The old proxy keeps the ports, and hands DokForge its visitors.** `install.sh --beside dokploy`
(or `coolify`) sets `DOK_AGENT_BESIDE`. DokForge's Caddy then opens no port of the server. It
joins the network the other proxy reaches its apps on, as `dokforge-edge-ID`, and takes plain HTTP
on port 8089 there. It believes the visitor's address when it comes from that network. An app of
the other platform is on it too and could make one up, until DokForge has the ports.

**One file is all DokForge writes on the other side:** `dokforge.yml`, in the folder their Traefik
watches. It has a router for each of DokForge's domains, with a priority above their own. It uses
only words every Traefik from 2.11 on knows, since one unknown word makes Traefik ignore the whole
folder. Traefik goes on getting the certificates.

**A domain moves when somebody switches it.** The agent reads which domains the other platform
answers: from the files in that folder, and from the labels of its containers and swarm services.
A domain it does not have comes to DokForge at once. One that both have stays there until an admin
switches it, and can be switched back; `nodes.switched` keeps that. If the folder or Docker cannot
be read, the file stays as it is: better nothing new than a domain taken by mistake. Every 20
seconds the agent asks for its own token through port 443, so the dashboard shows it when requests
do not arrive.

**Data is copied on the server.** Moving in remembers what each service was there
(`service_origins`). For a database, the new container joins the old one's network for as long as
its own tools copy, so nothing is opened to the internet. Files are copied by a helper container
that has the old volume or folder read-only and no network. It looks for room before it deletes
anything, and the new app is stopped meanwhile. DokForge never changes the old app, and stops it only
when somebody [moves it over](0137-moving-an-app-over.md).

**Taking over the ports is one step, and is undone if it fails.** The agent copies usable
certificates from Traefik's `acme.json` into Caddy's storage, stops the other proxy, keeps it from
starting with the server, and opens the ports. If Caddy does not start, the other proxy gets them
back. Someone can also give them back later. The dashboard is itself reached through these ports,
so the request is answered before the step begins, and the page then watches for the result. A
proxy that runs as a swarm service is scaled to zero. If the platform itself has been gone for
five minutes, DokForge takes the ports by itself. How a move ends is in
[ADR-124](0124-removing-the-other-platform.md).

## Consequences

- Moving over needs no second server, no DNS change and no open database. Both platforms run for a
  while, so the server needs memory and disk for both.
- Until the ports are taken over, requests take one more step, and Traefik's limits count: by
  default it breaks off an upload that takes longer than a minute.
- What people save in the old app after a copy does not come along. The guide says to stop it, copy
  once more, and then switch.
- Domains that only the other platform has, its own dashboard's too, answer nobody once DokForge has
  the ports. The dashboard names them before.
- The agent depends on where Dokploy and Coolify keep their proxy's folder and what they call it.
  If that changes, the agent says that requests do not arrive.
- Coolify with Caddy as its proxy is not supported.

## Alternatives considered

- **Passing the encrypted connection through.** DokForge would get its own certificates, but Traefik
  keeps the challenges of Let's Encrypt to itself, so it could not until it has the ports. Each
  switch would show a certificate error for some seconds.
- **Taking the ports first, and handing the rest to the old proxy.** Then the first thing DokForge
  does is stop what everybody uses. It has to earn that.
- **Other ports for DokForge.** Visitors would need them in the address, and Let's Encrypt needs 80
  or 443.
- **Reusing the old volumes in place.** It is faster, but there would be no way back, and two
  databases on the same files destroy them.

# ADR-070: Apps that sleep while nobody visits

- **Status:** Accepted
- **Date:** 2026-12-23

## Context

A server is often full of apps that few people open: staging, previews of pull
requests, demos, a tool used once a week. Each holds its memory all day. An
app that stops while idle and starts for its next visitor lets the same server
hold many more of them, if the visitor hardly notices.

## Decision

**Asked for, per app.** A service may have `sleep_after_minutes`: after that
long without a visitor (5 minutes to 7 days) it sleeps. Nothing sleeps by
default. Previews may have a time of their own, for all of them. The setting is
not part of the spec: changing it deploys nothing and waits for no review, as
with maintenance mode.

**The server decides by itself.** The agent stops and starts the container. It
keeps working while dokd is down, as serving visitors must.

**Requests go through the agent.** Caddy sends the domains of an app that may
sleep to a Unix socket of the agent, in the folder it already shares with
Caddy, and the agent forwards them to the container. So the agent counts who
visits, and holds a request while it starts the container. Going to sleep and
waking change nothing in Caddy's config, and no reload can cut a visitor off.
The container itself is the second upstream, so an app that is awake is still
reached while the agent restarts. Apps that never sleep do not take the detour.

**One start, however many come.** Everybody who arrives while the app starts
waits for the same start. A request is passed on once the app's health check
passes, with its body. A browser that has waited 12 seconds gets a page that
says the app is waking up and loads again by itself; other clients keep
waiting, for as long as the health check allows.

**What counts as a visit.** Any request to its domains, and it stays awake
while one is open, such as a WebSocket. DokForge's own uptime checks do not
count and do not wake it: the agent answers them itself, with a header, and
they count as up. An open shell or file browser keeps it awake.

**Only where DokForge sees every visitor.** Databases, services without a
domain, with published ports, or with several replicas do not sleep. Requests
from other services over the private network are not seen: they neither wake an
app nor keep it awake, and the dashboard says so, as it does for apps that work
by themselves on a timer.

**Not down.** Its state is "asleep": no alert, and a server upgrade, a move
or a deploy treats it as running. A deploy wakes it first, so the new version is
checked and takes over as always. An app that does not start when woken is
"failed", with the reason, and raises the usual alert.

## Consequences

- The first visitor waits as long as the app takes to start. The dashboard
  shows how long that was the last time.
- Bots and outside monitors are visitors too: a site they visit every few
  minutes never sleeps.
- Each request to such an app passes through one more program on the server.
- While an agent restarts, a sleeping app cannot be woken; its visitors get an
  error for those seconds.
- Copying changes between environments leaves the setting out: that staging
  sleeps and production does not is the point.

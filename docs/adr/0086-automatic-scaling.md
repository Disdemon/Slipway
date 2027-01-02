# ADR-086: Automatic scaling

- **Status:** Accepted
- **Date:** 2026-12-23

## Context

A service can run as several replicas (ADR-034), but somebody had to choose the
number. Chosen for the busiest hour, most of them do nothing for the rest of
the day. Chosen for a quiet one, visitors wait when it gets busy, and it is
often the middle of the night when it does.

DokForge already measures each replica once a minute: its CPU use (ADR-014) and
its requests (ADR-073).

## Decision

**A service can have its number of replicas follow how busy it is.** One sets
the fewest and the most it may have, and what each should do: use some percent
of its CPU, 70 unless set, or get some number of requests a minute, or both.
It is in the service's settings, `dok scale --min 2 --max 6 web`, and
`autoscale` in `dokforge.toml`. A number that stays is still what a new service
has.

**The number is worked out, not felt for.** It is what all replicas did
together in a minute, divided by what each should do, rounded up. With both CPU
and requests, the larger number counts. CPU is a share of the service's CPU
limit, or of one core if it has none.

Only what was measured counts. A replica that is still starting is not assumed
to be as busy as the others: that would ask for more and more of them.

| | When | How many |
| --- | --- | --- |
| More | Two full minutes in a row need more | What the quieter of the two needs. Twice as many if all use 95% or more of their CPU limit, because nobody can see then how much more they would use |
| Fewer | Ten minutes all do with fewer, at least eight of them and the last measured on every replica | What the busiest of them needs, with 10% to spare |

Only minutes since the last change or deploy count. During a deploy or a move
nothing changes. A server that is not heard from never leads to fewer.

**More replicas must not make a server fall over.** Those beyond the fewest
only start on a server that is connected, uses less than 90% of its CPU, and has
the memory for one more, by what the others use now and by what is reserved
(ADR-059). Replicas that just started and are not in the servers' numbers yet
are counted too. If there is room for some, those start. None is left waiting,
and the service's settings say how many it wants and how many there is room for.

The fewest replicas are placed and spread like a number that stays. The others
are not moved to spread them: they come and go anyway.

**A replica leaves in two steps.** First every proxy stops sending it visitors.
Thirty seconds later it is stopped as in any deploy: it is asked to stop, and
has time to finish. If the service gets busy meanwhile, it stays.

**Domains point at the servers of the fewest replicas**, which are always there.
A visitor's resolver may remember an address for hours, and a replica that was
added may be gone by then. The proxies of those servers send visitors to all
replicas over the mesh. DokForge sets the DNS records it manages that way, and
the settings say which servers to use for others.

**It is not mixed with a number that stays.** Setting the number by hand is
refused while it is on, also for the AI (ADR-039). A `replicas` in
`dokforge.toml` turns it off, as the file says what the service should be. In a
Compose file, which has no way to say it, `deploy.replicas` is left alone then.
What cannot have replicas cannot have this either, and such a service does not
sleep (ADR-070) and is not moved by hand (ADR-060). Copies of an environment and
previews start without it.

**Every change says why**, such as "replicas 2 → 4, busy: 91% CPU each". It is
on the project's timeline and in the audit log, as `service.autoscale`.

## Consequences

- It takes about three minutes from the start of a rush until more replicas
  start, plus the time to pull the image and pass the health check. A rush of a
  minute passes unnoticed. Set the fewest high enough for what comes suddenly.
- With one replica as the fewest, all visitors arrive at one server, though
  others answer. If that server goes down, so does the domain, as with any
  service that runs once (ADR-034). Two is better for what must stay up.
- Requests are counted from the request logs. While those are off, it adds
  replicas by CPU and removes none, and says so.
- An open connection, such as a WebSocket, is cut when its replica stops, as in
  a deploy.
- It scales services, not servers: it buys none.

## Alternatives considered

- **By memory.** Few programs give memory back when they are done with it, so
  replicas would come and never go. A memory limit and alerts are better for it.
- **By response time.** A slow database makes all replicas slow, and more of
  them make the database slower.
- **Asking agents every few seconds.** Reacting faster needs measurements that
  are also noisier, and replicas that start and stop all day. The minutes there
  are already are the same ones the charts show, so anybody can check a decision.
- **Buying servers by itself.** It spends money without anybody's yes. The
  settings say when there is no room, and adding a server is one step
  (ADR-044).

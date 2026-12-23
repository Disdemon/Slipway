# ADR-059: Limits next to real use, and reserved memory and CPU

- **Status:** Accepted
- **Date:** 2026-12-22

## Context

A service can have a memory and a CPU limit, but nothing says what to set them
to: people guess, or leave them empty. Nothing keeps memory for the app that
matters most either, and nobody sees that a server has promised more than it
has until it runs out.

## Decision

**What a service uses is shown next to its limits**: now, and the most in the
seven days that metrics are kept. With replicas it is the replica that uses
most, since each has the whole limit.

**Slipway suggests a memory limit**, one and a half times the most used,
rounded up to 64 MiB. It does so only after 20 hours of measurements, and only
when the service has no limit, came within a tenth of it, or has more than
twice what would fit. It is a button that fills in the field. Nothing is
changed on its own, and new services get no limit by default: a wrong one stops
an app that would have run.

**No CPU limit is suggested.** An app at its CPU limit is slow rather than
gone, and a limit that fits the busiest minute wastes the CPU all day.
Reserving CPU does what people want from a limit.

**A service can reserve memory and CPU**, up to its limits.

- Reserved memory is Docker's `MemoryReservation`: the kernel takes it back
  last. It also lowers the container's OOM score by as much, so the memory an
  app reserved does not count against it when something must be stopped.
- Reserved CPU is Docker's `CpuShares`, 1024 for each tenth of a core. Every
  other container has 1024, so nothing changes for them. It is a weight, not a
  guarantee, and matters only while the CPU is busy.

**Placement prefers a server with room** for what is reserved, by its newest
metrics and after what ADR-057 keeps back. If none has room the service runs
anyway: a promise that cannot be kept is better shown than an app that does not
start, above all when a server just failed. A running service is never moved
for it.

**A server that reserves more than it has gets a warning** on the Servers page
and in `slip nodes list`. Limits that add up to more than there is only get a
note. That is common, and fine while they are not all reached at once.

**Older agents** would run the container without what is reserved, under a
different hash. slipd refuses such a deploy and says which server to upgrade.
Previews reserve nothing: what is kept for an app is not kept again for each
pull request.

## Not done

A builder's own limits (ADR-008) are not counted. Swap, CPU pinning and rules
that spread services by label are left out on purpose.

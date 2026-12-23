# ADR-062: Logs and metrics of a whole project

- **Status:** Accepted
- **Date:** 2026-12-22

## Context

Logs and metrics belonged to one service. A failed checkout goes through three
of them, and finding which one is at fault meant opening each in turn.

## Decision

**An environment has a Logs page and a Metrics page** beside its map.

**Live logs are asked of every service and put in order by time.** The answer
says, for each service, how far it got, and the next question starts there. One
time for all would lose lines: servers' clocks differ, and they are not asked
at the same moment. A server that is away is named, and does not hide the
others.

**Stored logs are searched service by service**, four at a time, with the
search each server already has (ADR-051). Where one server looked back only
part of the way, older lines of the others wait for the next page, so that the
list has no holes.

**Metrics are the sum of the environment, and a row for each service** with
what it uses now and a small line for the range. A chart with a line for each
service would need more colours than people can tell apart.

Everyone who can see the project can see both, as with a single service.

## Consequences

- One request covers at most 40 services. Larger environments choose some.
- A live page asks each service's server every two seconds while it is open
  and in front.
- With replicas, the live page shows the first one. History has them all.

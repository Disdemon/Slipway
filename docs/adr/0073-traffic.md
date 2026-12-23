# ADR-073: Traffic of each service

- **Status:** Accepted
- **Date:** 2026-12-23

## Context

Slipway showed what a service uses, not what its visitors get. How many
requests came in, how many failed and how slow they were could only be worked
out from single lines of the request logs (ADR-051). It is the first thing
people look for when something feels wrong, and nothing alerted when a running
service answered with errors.

## Decision

**The agent counts what it already reads.** Every request to a service's domain
passes its log follower. Besides storing the line, it adds the request to that
minute's counts for the workload: by status class, bytes sent, and a histogram
of response times. The proxy, the visitor and the app notice nothing, and there
is no script in anyone's pages.

- Minutes go to slipd with the metrics (ADR-014), at the same moment, and are
  sent again until it takes them. A minute is stored once, so a repeat adds
  nothing. A line read after its minute was sent counts in the next one.
- The histogram has fixed bounds, from 1 ms to 30 s. Counts of replicas, servers
  and minutes can then be added up, which percentiles cannot. A percentile is
  estimated within its bucket, and shown as such: "half were as fast as this".
  The bounds never change, since servers of different versions report to one
  slipd.
- A request the visitor gave up on (status 0) counts as a 4xx. A WebSocket
  counts as answered but has no response time: it lasts as long as the visit.
- The maintenance page's answers are not counted: they are not the service's.

slipd keeps them 7 days in `workload_traffic`, a row for each minute that had
requests, and leaves them out of its own backups as it does metrics.

**Pages are counted on request, on the servers.** Which pages are busy, slow or
failing is not sent every minute: it would be many rows, and most are never
looked at. The dashboard asks each server to go through its stored request lines
for the range, with the same limits as a log search. Parts of a path that are
numbers or IDs become `:id`, so `/orders/17` and `/orders/18` are one page. If a
server runs out of time, the answer says from when on it is complete.

**An alert, `error_rate`:** more than 10% of a service's requests ended in a
server error over 5 minutes, and at least 20 came in. Percentage and window can be
changed like those of other rules, for everyone or a project. It resolves at half
the percentage, and not because visitors gave up. 4xx answers do not count:
scanners cause them on every public address.

**One tab.** Traffic is at the top of a service's Metrics tab, above what the
service uses, on the same time range, with deploys and alerts marked. A page
leads to its requests in the logs. A project's Metrics page has all its
requests together and each service's share.

## Consequences

- Traffic needs request logs, which are on by default. Switched off, the
  dashboard says so.
- Only requests through a domain are counted, not those between services. The
  redirect from HTTP to HTTPS is not counted either. Slipway's own uptime
  checks are, like any visitor's.
- Counts not sent yet are lost when the agent restarts, usually under a minute.
- A server with an older agent sends none until it is upgraded.
- Channels that get every rule start getting `error_rate` after the upgrade.
- Migration 0050 adds the table.

## Alternatives considered

- **Summing up stored lines for the charts too.** No new table, but a week's
  chart would read up to a gigabyte on each server every time.
- **Caddy's own metrics.** They count per server and handler, not per domain,
  and labelling them by host is costly with many domains.
- **A script in the pages,** as web analytics have. It sees visits and
  countries, but must be added to every app, misses APIs, and is a privacy
  question. This is about whether the app works, not who visits.

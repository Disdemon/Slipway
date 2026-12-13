# ADR-051: Stored logs, request logs and log drains

- **Status:** Accepted
- **Date:** 2026-12-13

## Context

Logs were read from the running container on request and never stored
(ADR-014). A search covered the last few thousand lines, and a replaced
container's output was gone, except a failed deploy's. There were no request
logs and no way to send logs to another tool. The user chose:

- Lines are stored on each server, not in slipd's Postgres.
- They are kept 7 days and at most 1 GB a server, both changeable.
- One kind of drain: HTTP with JSON.
- Request logs are on for every service domain.

## Decision

### Storage on each server

The agent follows each of its workload containers and appends every line to
a store in its data directory (`internal/logstore`), one folder a service and
workload.
Lines go into an open file that is gzipped when it reaches 2 MB or is an hour
old. The oldest files are deleted when they pass the retention, or when the
store passes its size limit, starting with whatever writes the most, so one
noisy service shortens its own history first. When the disk holding the store
is 95% full it holds itself to 100 MB. A sealed file is synced before it
replaces the open one; a file that still turns out unreadable is skipped by a
search, which says so, and keeps what it could read.

Lines are kept under the service's ID, not its workload name: two services of
different projects can have had one workload name (ADR-010), and a search of
one must not show the other's. What is not UTF-8, such as Latin-1 text, is
replaced as it is read, since lines travel as protobuf strings.

A line outlives its container: before the agent removes a container, in a
deploy, a scale-down, a delete or a failed rollout, it reads what is left of
its output. The wait is capped at 10 seconds, so logs never hold up a deploy
for long. The agent remembers how far it read each container, and reads on
from there after a restart. Of a container that was running before the agent
first looked, it reads the last 10,000 lines.

Only a service's own containers are stored and drained. The output of a
pre-deploy command (ADR-048), a cron run or a build stays with its deploy,
run or build record, which already keeps it.

A search goes to every connected server, since a service may have run on any
of them, and slipd merges the answers. Viewers may search and each search
decompresses files on servers that have apps to run, so it is bounded: a
server runs 4 at once and refuses more, a member 2 at once and 30 a minute
after a burst of 10. A server stops after 8 seconds and answers with what it
has; slipd also sends it a 10 second deadline, so nothing searches for no one. It filters by time, by text ignoring
case, and, for lines that are JSON objects, by field (`level=error`,
`status>=500`). Where one server could not look as far back as the others,
the result stops at that time and says so, so that paging back leaves no
holes.

### Request logs

Caddy writes an access log for service domains, not for the dashboard or
status pages, to a file in the directory it already shares with the agent.
It records the time, method, host, path, status, duration, size, protocol and
client address. Query strings, headers and cookies are filtered out before
the line is written. The agent tails the file and stores each request with
the workload its domain is routed to. Caddy keeps the file under 10 MB with
one old copy.

The logging is part of the configuration the agent already loads, so it adds
no reloads: it changes only when routes change, and when request logs are
switched on or off.

### Drains

A drain is a URL that new lines are POSTed to, as NDJSON or a JSON array,
with any headers it needs. It gets containers' output, request logs or both,
of every project or some. Each server posts its own lines, so a drain works
while slipd is down. Batches go every two seconds, or sooner when 500 lines
wait. A failed batch is retried with a backoff of up to a minute; one the
endpoint refuses with a 4xx (other than 408 and 429) is dropped after three
tries. Redirects are not followed.

The URL and header values are sealed in the database like other secrets, and
the API and dashboard show only the host and the headers' names. Plain HTTP
is accepted only for loopback and private addresses, and clouds' metadata
names are refused. A failed delivery or test reports the status and the
connection error, never what the endpoint answered.

## Consequences

- A server's stored lines are searchable only while it is connected, and are
  lost with the server.
- A drain's queue is in memory, 8 MB at most: when an endpoint is down long
  enough the oldest lines are dropped, and counted, and what is queued is
  lost if the agent restarts. The lines are still stored on the server.
- When the disk is full, lines that cannot be written are dropped and
  counted, apps keep serving, and drains still get them.
- Request paths are stored and drained. An app that puts tokens in paths
  should have request logs switched off.
- Behind another proxy, such as Cloudflare's, the client address recorded is
  that proxy's.
- There is no search across services, and the AI and MCP tools still read the
  running container's output.
- Log settings are one set for the whole installation.

## Alternatives considered

- **Lines in slipd's Postgres.** One place to search, and history that
  outlives a server, but every line crosses the network, and the database
  that runs the platform grows with the chattiest app.
- **Running Loki or another log database.** Capable, but one more service to
  run, size and upgrade on a small server.
- **Docker log drivers.** They send output elsewhere but do not cover request
  logs, and changing a driver recreates containers.
- **Syslog and OTLP drains.** Not built: many tools take JSON over HTTP, and
  a collector can turn it into the others.

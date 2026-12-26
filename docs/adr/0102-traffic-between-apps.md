# ADR-102: Traffic between apps, counted in the kernel

- **Status:** Accepted
- **Date:** 2026-12-25

## Context

The map shows what visitors ask of an app (ADR-073), because that passes our
proxy. What apps send each other goes straight from container to container,
over the bridge of their environment or the mesh (ADR-016), and nothing of ours
sees it. The lines on the map said who may talk to whom, not who does.

Whatever counts it runs all the time on small servers, so it has to be cheap,
and it may not be able to hold traffic up. We tried it first, on GitHub's
machines with Ubuntu 22.04 (Linux 6.8), 24.04 and 24.04 on ARM (Linux 7.0):

| | |
|---|---|
| 200 downloads of 1 MB, a connection each | 200 connections and 200.4 to 200.5 MB counted: the data and 0.2% headers |
| Redis answering as many tiny requests as it can, 50 at a time | 2.0%, 2.2% and 3.0% fewer a second while counting, the average of three runs each |
| Reading the counts | 0.06 to 0.18 ms |
| After `kill -9` of the agent | nothing left in the kernel |

That is the worst case: a core kept busy with nothing but tiny packets.

## Decision

- **A small eBPF program counts, on the root of the cgroups** (`cgroup_skb`,
  egress), so it runs for each packet a socket on the server sends. If both
  addresses are in the mesh it adds the packet's length to a table by pair, and
  one to the connections for a TCP packet with SYN and not ACK. It always lets
  the packet pass. `internal/links` has it as instructions in Go, loaded with
  `github.com/cilium/ebpf`: no compiler, headers or files on the server.
- **Lengths and addresses only.** It reads the IP header and one byte of TCP
  flags, never what is sent.
- It is attached with a link, which the kernel drops when the agent ends. So it
  needs Linux 5.7. On an older one it does not start, rather than leave a copy
  behind at each crash.
- **Each server counts what its own containers send.** What came back is in the
  count of the other one's server. The agent turns addresses into workloads
  every minute; for one on another server it sends the address, and slipd knows
  who reported it. A server can only report its own workloads.
- slipd keeps `workload_links` like the other metrics: a row a minute for 7
  days, a row an hour for 30, not in its own backups.
- `GET /projects/{project}/traffic/between` adds the two directions of a pair
  together. The app that started the connections is the one that calls. If none
  was started because they are kept open, it is taken to be the one that is not
  a database, and the answer says it is a guess.
- **The map draws it on the lines it has**, and adds a line for apps that talk
  though no setting names the other. An app's Metrics tab has the numbers.

## Consequences

- No agent beside the app, no library in it, any protocol.
- Bytes and connections, not requests: those would mean reading what is sent.
- The first minute after an agent starts is missing, and what a container sent
  in the seconds before it went live.
- The proxy, cron runs, pre-deploy commands and shells are left out: they are
  not services on the map.
- A server that cannot count says why, and the Metrics tab repeats it.

## Alternatives considered

- **The kernel's connection table** (conntrack). It did not see one packet
  between two containers on one bridge, which is most of them, unless traffic
  over bridges is sent through the firewall. That changes the server for
  everything on it.
- **Reading the containers' sockets** now and then. Cheap, but the kernel
  forgets the bytes of a connection when it closes, so apps that open one per
  request would show next to nothing.
- **A proxy beside each app**, as service meshes have. It could count requests,
  for memory and delay on every call.
- **A ready-made eBPF agent.** They do much more: they trace requests, languages and hosts, with storage of their own.

# ADR-057: Protecting the server from its apps

- **Status:** Accepted
- **Date:** 2026-12-22

## Context

Apps on a server share its memory, disk and process table with each other,
Slipway, Docker and SSH. A service may have a memory and a CPU limit, but
does not by default, so one app with a leak could have the kernel kill slipd
or the edge proxy, or leave the server too short of memory to sign in to. And
Docker keeps everything a container writes in a file with no limit, which
fills the disk sooner or later.

## Decision

**Apps together may not use all the memory.** Their containers go in a systemd
slice, `slipway.slice`, whose limit is the server's memory less a tenth: at
least 256 MiB and at most 2 GiB, but never more than a quarter. When apps reach
it, the kernel kills one of them, not something outside the slice. The agent
sets the limit each time it starts, so a resized server gets a new one. This
needs Docker's systemd driver on cgroup v2, which current Ubuntu and Debian
have; elsewhere the agent logs that no memory is kept back.

**The kernel kills apps first** when the whole server is out of memory. Their
containers have an `oom_score_adj` of 500. slipd, the agent and slipd's own
Postgres have -500. BuildKit has 900: a build can run again.

**An app may have 4096 processes and threads.** That is far more than one
needs, and keeps a fork bomb from using up the server's.

**Docker keeps 30 MB of each container's output,** in three files. The Docker
client sets this on every container Slipway makes, not in each one's settings:
the edge proxy and BuildKit are made again when theirs change, and a new edge
proxy interrupts every site. If someone chose another log driver for the
server, it is left alone. Slipway's own stored logs (ADR-051) are separate and
have their own limits.

**Containers that already run keep what they have** until their next deploy.
Making them again for this would restart every app at an upgrade.

## Not done

No service gets a memory limit it was not given: any number would be wrong for
some app, and the slice already protects the server. The process limit cannot
be changed per service until someone needs it.

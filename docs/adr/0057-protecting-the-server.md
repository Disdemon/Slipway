# ADR-057: Protecting the server from its apps

- **Status:** Accepted
- **Date:** 2026-12-22

## Context

Apps on a server share its memory, disk and process table with each other,
DokForge, Docker and SSH. A service may have a memory and a CPU limit, but
does not by default, so one app with a leak could have the kernel kill dokd
or the edge proxy, or leave the server too short of memory to sign in to. And
Docker keeps everything a container writes in a file with no limit, which
fills the disk sooner or later.

## Decision

**Apps together may not use all the memory.** Their containers go in a systemd
slice, `dokforge.slice`, whose limit is the server's memory less a tenth: at
least 256 MiB and at most 2 GiB, but never more than a quarter. When apps reach
it, the kernel kills one of them, not something outside the slice. The agent
sets the limit each time it starts, so a resized server gets a new one. This
needs Docker's systemd driver on cgroup v2, which current Ubuntu and Debian
have; elsewhere the agent logs that no memory is kept back.

**One app may use a sixteenth less than that,** at most 1 GiB less (added
2026-12-23). When the slice itself is full, every app that needs a page waits
while the kernel frees some, not only the one that filled it. An app that
reaches a ceiling of its own waits alone. Measured on six CI machines with an
app that takes all it can get, two small apps next to it had answers slower
than half a second in 5 of 18 runs without the ceiling, the slowest 1.8
seconds, and in none of 18 with it, the slowest 0.14 seconds. Memory reserved
for the small apps made no difference, and taking swap away from all apps
helped less and would stop apps that now fit because of it.

The ceiling is a container's memory limit with any amount of swap, so an app
keeps the swap it had. A limit set higher than the ceiling becomes the ceiling.
An app that reserves more than the ceiling gets none, since Docker refuses a
limit below what is reserved. The container has a label that says nobody set
the limit, so metrics and alerts do not show it as the app's. Several apps can
still fill the slice together.

**The kernel kills apps first** when the whole server is out of memory. Their
containers have an `oom_score_adj` of 500. dokd, the agent and dokd's own
Postgres have -500. BuildKit has 900: a build can run again.

**An app may have 4096 processes and threads.** That is far more than one
needs, and keeps a fork bomb from using up the server's.

**Docker keeps 30 MB of each container's output,** in three files. The Docker
client sets this on every container DokForge makes, not in each one's settings:
the edge proxy and BuildKit are made again when theirs change, and a new edge
proxy interrupts every site. If someone chose another log driver for the
server, it is left alone. DokForge's own stored logs (ADR-051) are separate and
have their own limits.

**Containers that already run keep what they have** until their next deploy.
Making them again for this would restart every app at an upgrade.

## Not done

No service gets a memory limit it was not given, apart from the ceiling: any
smaller number would be wrong for some app, and the slice already protects the
server. The process limit cannot
be changed per service until someone needs it.

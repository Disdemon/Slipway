# ADR-058: Recovering running apps, and saying what happened

- **Status:** Accepted
- **Date:** 2026-12-22

## Context

A health check decides whether a new version gets traffic (ADR-006), and is
never run again. Docker restarts an app that exits, but not one that hangs: a
frozen app stays down until someone notices. One that crashes at once is
restarted every minute for ever. And a container killed for its memory looks
like any other crash: the exit code is 137 and Docker forgets the rest when it
restarts it, moments later.

## Decision

**The agent keeps checking the page of each running app**, every 30 seconds,
and every 10 while it does not answer. After a minute without an answer it
restarts the container. It checks the same page as a deploy does: the health
check's path, or the home page of an app with a domain. A path someone chose
must answer without an error. For the home page any answer will do, an error
too, since an app that answers is not frozen. An answer may take 10 seconds.

**Only pages are checked, not bare ports.** The kernel accepts connections for
an app that is stuck, so a port says little, and MySQL shuts out a host that
connects and hangs up too often.

**Restarts cannot make things worse.** At most one container per server and
minute is restarted for not answering. If none of three or more apps answers,
none is: the server or its network is the likelier reason. After five restarts
that did not help, the container is left running, and the alert stays. The
agent restarts containers in its reconcile pass, so never during a rollout of
the same app or a volume backup.

**An app that keeps crashing is paused.** After 15 crashes in 15 minutes it is
stopped for 5 minutes and tried again, and paused again after 8 more. It is
never given up on: often a database it needs comes back. An exit with code 0,
or after a signal somebody sent, is not a crash. A new deploy starts afresh.

**Why a container exited comes from Docker's event stream**, which reports
exits, signals and memory kills as they happen. The agent also reads the last
hour of it when it starts. It sends slipd facts, and slipd words them, once,
for the dashboard, `slip`, alerts, the AI diagnosis and MCP: "ran out of
memory and was restarted. Its limit is 512 MiB." A failed deploy says so too.

**Two alert rules**, `out_of_memory` and `not_answering`, each hold for half an
hour after the last time, so an app that fails every few minutes is one alert.
An app that is paused counts as down, also while it is tried again.

**One switch per app turns this off** (`health.no_restart`). It is not part of
the hash that names containers, so changing it deploys nothing, and an older
agent, which does none of this, needs no refusal. Databases always have it off:
stopping one in the middle of a crash recovery could make it take longer.

## Not done

An app with neither a domain nor a health check path is not checked while it
runs. What went wrong is kept in the agent's memory and Docker's events, not
in the database: the alerts are the lasting record.

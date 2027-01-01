# ADR-126: Servers that restart, run long, or run busy

- **Status:** Accepted
- **Date:** 2026-12-31

## Context

Between slipd and an agent everything worked on a good day. We looked at the other days: the
agent is stopped in the middle of a deploy, a connection lasts for a year, a server is off
for longer than its certificate is valid, its clock is wrong, a program prints bytes that
are not text, or a server runs so much that its settings are megabytes. Each of these either
did harm or stopped a server from getting changes, without saying so.

## Decision

### A deploy the agent was stopped in

The agent took any running container of the right version for a good one. Stopped while it
waited for a new version's health check, for an upgrade or a reboot, it came back, found the
new container, put it live unchecked and deleted the old one.

**The agent writes a rollout down before it changes anything**, in `rollouts.json`: the new
container, and what it stopped for it. The next agent finds the entry and goes on with the
health check. It fails, and is rolled back and reported, as any other would. A container
without an entry has passed, so those from before this change are left alone.

### Certificates

A server's certificate is valid for a year and was renewed only when a connection started.

- **The agent looks every 6 hours.** slipd ends a connection 30 days before the certificate it
  was made with expires, which makes agents of any version come back with their new one.
- **An expired certificate can be renewed for 90 days, and do nothing else.** It still proves
  who is there: our CA signed it, TLS has the caller prove that it holds the key, and a
  server that was removed is refused as before. To keep an old copy of a server's files
  from being used, slipd remembers when the newest certificate a server has connected with
  expires, and refuses to renew an older one. It goes by what was used, not by what was
  handed out, or a server that lost the answer could never come back.

After 90 days the server has to join again.

### Reports always get through

The protocol takes only text, and one wrong byte in one log line had the whole report
refused, again and again. No deploy, build or backup on that server ended any more. The same
happened with more than 100 cron runs, or over 4 MiB.

**The agent replaces what is not text, and shortens the longest outputs until the report
fits. slipd leaves out what is too much** instead of refusing the rest. When reports are not
taken for a minute, the agent's log says so.

### Settings that are too large

gRPC takes 4 MiB a message. Agents now take 32 MiB, and say so; slipd keeps to what each one
takes. A deploy that brings a server over its limit fails with a message that says why, and
is rolled back. If there is none to fail, the server stays connected, keeps what it runs,
and its page says that it gets no changes.

slipd also sends less: at most 50 waiting builds and 50 backups at a time, and only the
images used in the last 90 days, at most 5,000, for a server to clean up.

### Clocks

**What slipd plans goes by slipd's clock.** Each state it sends says when it was signed, and
the agent counts on from there for cron runs, instead of asking its server. A run is never
taken to have started before it was due. Agents send their clock with their measurements
once a minute; one that is over a minute off shows on the server's page, sends the alert
`clock_off` after 10 minutes, and has the times of its measurements put right.

### A cron run that ended runs once

The agent deleted a run's container before slipd knew how it had ended, so an agent that
restarted in between ran the command again. **It now writes the result down first**, in
`cron-results.pb`, and keeps it until slipd has it.

## Consequences

- A deploy that was going on when the agent stopped takes longer: its health check starts over.
- A server whose disk is full cannot write a rollout down. It then goes on as before.
- slipd does not change a server's clock. Whoever runs the server does.
- An old agent with a clock that is behind still starts cron runs late, until it is upgraded.
- A cron command can still run twice if the server loses power between its end and the
  write. Nothing outside the command can rule that out.

## Alternatives considered

- **Labels on the container for a rollout's state.** Docker cannot change a label later.
- **Certificates that do not expire.** Then a stolen one is good for ever.
- **Only a larger limit in gRPC.** The limit would be reached later, and in the same silence.
- **Setting the server's clock from the agent.** It would fight the service that does so.

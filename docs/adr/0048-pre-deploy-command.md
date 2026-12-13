# ADR-048: Pre-deploy commands

- **Status:** Accepted
- **Date:** 2026-12-13

## Context

Most apps with a database have a step between building a new version and
serving it: applying its migrations. Without one, people run it inside the
new container at start, where every replica and restart runs it, or by hand
after the deploy, when the new code already serves the old schema. Other
platforms, among them Render, Railway and Dokku, offer a pre-deploy or
release step.

Slipway's deploys are health-gated and never take the old version down
before the new one is ready (ADR-006). The step has to keep that promise: a
migration that fails or hangs must leave the old version serving.

## Decision

**A service has at most one pre-deploy command**, part of its spec:
`command` and `timeout_seconds` (10 minutes by default, at most 1 hour). It
is kept with each deploy, so a rollback restores it. It is set with
`slip pre-deploy`, `slip run --pre-deploy`, `pre_deploy` in
`slipway.toml`, or in the dashboard's service settings. A database Slipway
runs takes none.

**It runs once per deploy**, after the image is built and before anything of
the new version rolls out. Every new deploy runs it: a new image, a variable
change, a redeploy, a manual rollback, a preview environment's. The one
exception is Slipway's automatic rollback: the old containers never stopped,
so there is nothing to prepare for.

**It runs in a container of its own**, made like a cron run's (ADR-033):
the new version's image, variables, secrets, volumes, private network and
limits; no published ports, network names, health check or restarts. It runs
while the old version serves, including for services that otherwise stop the
old container first, so volumes are mounted by both for that time. A command
with shell syntax runs with `/bin/sh -c`; a plain one runs directly. An
image whose entrypoint is a shell with `-c`, as those Railpack builds are,
gets the whole command as that shell's argument.

**One server runs it.** slipd tells the node of the first replica to run it,
and the others to wait. The command's state is part of each workload in the
desired state: run, wait, or failed. The agent reports how it goes and, once
it ends, the last 64 KiB of its output; slipd records both on the deploy
(`pre_deploy`, `pre_deploy_output`, migration 0035) and then tells every
node to go ahead. A deploy succeeds only after the command has.

**The agent does not block on it.** A pass starts the container and later
passes look at it, woken when it ends, so a long migration holds up nothing
else on the server. The finished container stays until slipd has recorded the
result: an agent restart, or a slipd outage, does not run the command again.
A newer deploy's rollout waits for a command still running, rather than kill
a migration halfway or run two at once.

**Failure.** A non-zero exit, or running past the timeout (the container is
stopped), fails the deploy with the reason. The old version keeps serving,
and the service rolls back to the last deploy that succeeded, as for a failed
health check. With no earlier deploy, the service stays stopped until the
next one. The output is shown by `slip deploys --output N`, in the
dashboard's deploy history, and to AI diagnosis; `slip run` prints it when
its deploy fails.

## Consequences

- A migration must be compatible with the version still serving: the old
  code runs against the new schema until the rollout ends, and if the deploy
  fails later, for example at its health check, the schema is not undone.
  Rolling back does not reverse migrations either.
- A failed or timed-out command is not retried. Fix it and deploy again.
- The command runs on one server, so on a first deploy it can start before a
  database on another server accepts connections, and fail. Deploying again
  runs it again.
- Servers need an agent that knows the step. An older agent ignores it, and
  the deploy stays pending; upgrade the servers (ADR-029) before using it.
- With replicas on an offline server, the deploy waits until its first
  replica moves (ADR-034), rather than risk running the command twice.

## Alternatives considered

- **`docker exec` in the running container.** It runs the old version's code
  and files, and there is no container before the first deploy.
- **Run it in the new container before the app starts.** Every replica and
  restart would run it, and a failure would look like a crash.
- **Run it from the control plane.** slipd is not on the servers' networks,
  and deploys must finish safely without it being there (ADR-006).
- **Block the reconcile pass until it ends.** Simpler, but an hour's
  migration would stop every other change on that server.

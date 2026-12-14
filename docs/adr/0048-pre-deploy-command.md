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
is kept with each deploy, so a rollback restores it. It is not part of the
spec hash that names a workload's containers: changing only the command or its
timeout is a new deploy that runs it and replaces no containers. It is set with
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
old container first, so volumes are mounted by both for that time. A volume
backup or restore that stops the service waits for the command to end before
it stops anything. A command
with shell syntax runs with `/bin/sh -c`; a plain one runs directly. An
image whose entrypoint is a shell with `-c`, as those Railpack builds are,
gets the whole command as that shell's argument.

**One server runs it.** slipd tells the node of the first replica to run it,
and the others to wait. As it hands the command out it records that server and
replica on the deploy (`pre_deploy_node`, `pre_deploy_replica`), and no other
is told to run it: failover and spreading leave that replica where it is, and a
newer deploy made meanwhile is run there too, where it waits for the earlier
command. Only once the server has been offline for longer than the command may
run, by which time its agent has stopped it, is another chosen. The command's
state is part of each workload in the desired state: run, wait, or failed. The
agent reports how it goes and, once it ends, the last 64 KiB of its output;
slipd records both on the deploy (`pre_deploy`, `pre_deploy_output`, migration
0035) and then tells every node to go ahead. A deploy succeeds only after the
command has.

**An older agent gets nothing that waits for one.** Agents say in their
desired-state request that they run pre-deploy commands. While a deploy waits
for one and a server of the service is connected with an agent that does not,
slipd fails the deploy, naming the server, before any node is handed the
command; it then rolls back as below. With nothing to roll back to, such a
server is left what it runs, held as it is, or, if no deploy ever succeeded,
is not given the service at all.

**The agent does not block on it.** A pass starts the container and later
passes look at it, woken when it ends, so a long migration holds up nothing
else on the server. The finished container stays until slipd has recorded the
result: an agent restart, or a slipd outage, does not run the command again.
A newer deploy's rollout waits for a command still running, rather than kill
a migration halfway or run two at once. A running command is stopped only at
its timeout, not because its workload left the server, or was removed. A
command reported as not started is not started by a later pass, since that
report ends the deploy.

**Failure.** A non-zero exit, or running past the timeout (the container is
stopped), fails the deploy with the reason. The old version keeps serving,
and the service rolls back to the last deploy that succeeded, as for a failed
health check. With no earlier deploy, the service stays stopped until the
next one. The output is shown by `slip deploys --output N`, in the
dashboard's deploy history, and to AI diagnosis; `slip run` prints it when
its deploy fails.

**Cron runs wait for it.** A cron run of the service (ADR-033) that would
start while the command is due would run the new image before the schema it
needs. slipd holds such a run: it stays queued, marked `hold` in the desired
state, and the agent does not start it. A run already started goes on.

- The command succeeds: the run starts on the new image.
- It fails: the run starts on the image of the container that serves, whatever
  the workload's spec then says. With no earlier version on the server, the
  run fails and says so.
- The run has waited as long as the command may run (its timeout, at most
  1 hour): it starts anyway on the serving image. It takes its variables,
  volumes and limits from the newest deploy. The limit is per job and deploy,
  counted from when a run of the job was first held for it: a run that
  replaces or follows one that gave up does not wait again. A run that gave up
  is not held again; a newer deploy holds the job's later runs afresh.

slipd decides this from the same read of the service that the rest of the
node's desired state is made from, so a run never gets a newer word than its
image, and the agent makes the run's container from the state that let it
start. The run records when it was held and let go, for which deploy, and how
the wait ended (migration 0039). A held run is not missed: the ten minutes its
server has to start it count from when it is let go, and its timeout from when
it starts.

## Consequences

- A migration must be compatible with the version still serving: the old
  code runs against the new schema until the rollout ends, and if the deploy
  fails later, for example at its health check, the schema is not undone.
  Rolling back does not reverse migrations either.
- A failed or timed-out command is not retried. Fix it and deploy again.
- The command runs on one server, so on a first deploy it can start before a
  database on another server accepts connections, and fail. Deploying again
  runs it again.
- Servers need an agent that knows the step. Upgrade them (ADR-029) before
  using it: until then deploys with a command fail on them.
- With replicas, a deploy whose command's server goes offline waits up to the
  command's timeout before another server runs it (ADR-034). If the first one
  was only cut off and the command had finished there unreported, it then runs
  a second time, after the first, never beside it.
- An agent from before this step cannot hold a run or start it on the serving
  image. Agents say in their desired-state request that they can (`cron_hold`);
  one that does not is not given a run that must wait, which stays queued until
  the command ends, however long its own wait. With nothing to roll back to,
  such a run is missed.
- Cron runs wait for the latest deploy's command only. If a newer deploy
  without one replaces a deploy whose command is still running, runs do not
  wait for that command.
- Deleting a service or preview does not stop a command still running for it;
  it ends within its timeout, and its volumes are removed after.

## Alternatives considered

- **`docker exec` in the running container.** It runs the old version's code
  and files, and there is no container before the first deploy.
- **Run it in the new container before the app starts.** Every replica and
  restart would run it, and a failure would look like a crash.
- **Run it from the control plane.** slipd is not on the servers' networks,
  and deploys must finish safely without it being there (ADR-006).
- **Block the reconcile pass until it ends.** Simpler, but an hour's
  migration would stop every other change on that server.

# ADR-033: Cron jobs

**Status:** Accepted

## Context

Apps need work done on a schedule: Laravel's `schedule:run`, a nightly
report, clearing old sessions, a sync from another system. Without
scheduled jobs, users run them from the host's crontab, outside Slipway's
roles (ADR-031), audit log (ADR-028), logs and alerts (ADR-014). Our
competitors take two approaches:

- **Coolify and Dokploy** run the command in the app's live container with
  `docker exec`. That fails when the container is being replaced or is
  down, and in images without a shell. Coolify silently drops a run that
  overlaps the last one: no history row, no notice.
- **Railway and Render** make a cron job a service of its own, run to
  completion. Railway skips an overlapping run silently; Render queues it.
  Both read schedules in UTC only.

None of the four lets you choose what happens to an overlapping run. None
alerts on a run that was skipped or missed.

## Decision

**A job belongs to a service.** Each app service (not a database: its
backups have their own schedule) has up to 20 cron jobs. A job has a
name, a schedule, a time zone, a command, an overlap policy, a timeout
and a number of retries. It can be switched off without losing its
history.

**Each run is a fresh container.** The container is made like the
service's own: the same image (the deployed one), the same variables
(secrets included), the same volumes, and the same private network and
mesh names. Unlike the service's container it gets no published ports, no
network names of its own, no health check and no restarts, so it never
clashes with the service or takes its traffic. It is removed once the
command ends. A run therefore works while the service is redeploying, and
needs no shell in the image: a plain command (`php artisan schedule:run`)
runs directly; one with shell syntax (pipes, `&&`, quotes, `$VARS`, globs)
runs with `/bin/sh -c`. It runs on the service's server, with the service's
memory and CPU limits; each server runs at most 4 at once and queues the
rest.

**Schedules.** A schedule is five standard cron fields, with month and
weekday names, or `@hourly`, `@daily`, `@weekly`, `@monthly`, `@yearly`.
It is read in the job's own IANA time zone (UTC by default), with tzdata
built into slipd. At a daylight-saving change, a job that names hours runs
once at a time the change repeats, and at the change itself for a time it
skips (Vixie cron's rule). A job that runs every hour keeps running every
real hour. The dashboard and `slip` show the next 5 runs, and the dashboard
checks a schedule as you type it.

**Overlap is a policy per job.** A run that is due while the last one is
still going is:
- **skipped** (the default), and recorded as skipped with the run it
  waited on;
- **queued**, starting when the running one ends;
- or it **replaces** the running one, which is stopped and recorded as
  cancelled.

Run now follows the same policy. With skip it refuses while a run is
going, rather than recording a skip you asked for.

**A run waits for a pre-deploy command.** While its service's latest deploy
waits for its pre-deploy command, a queued run is held, then started on the
new image if the command succeeds and on the serving one if it fails or takes
too long (ADR-048). A held run is late, not missed. It is still the job's
active run, so the overlap policy applies to later times: with skip they are
recorded as skipped, but do not alert, since nothing went wrong, and they end
what an older run alerted; with replace
the new run waits in its place, for no longer than it would have. Its timeout
counts from when it starts.

**Timeouts and retries.** A run that goes past its timeout (1 hour by
default, from 1 minute to 24 hours) is stopped (SIGTERM, then SIGKILL 10
seconds later) and recorded as timed out. A failed or timed-out run is
tried again up to `retries` times (0–5): 30 seconds later, then 1 minute,
2 minutes, and so on, up to 10 minutes.

**Missed runs are recorded.** slipd's scheduler looks every 15 seconds. A
scheduled time it handles more than 2 minutes late (because slipd was not
running) is not run. It is recorded as one missed run with how many times
were missed, and the newest time still runs if it is within the 2
minutes. A run its server has not started 10 minutes after it could is
missed too (the server is offline). A run its server has not reported on
10 minutes past its timeout fails. We do not catch up on missed runs: for
most jobs, running a pile of them at once is worse than skipping them.

**History.** Each run keeps its trigger (schedule, manual or retry), try
number, server, scheduled, start and end times, exit code, a message, and
the last 256 KiB of its output. Runs are kept for 30 days; each job keeps
its newest run even when that run is older.

**Alerts.** There are two new built-in rules, sent through the existing
channels. `cron_failed` fires when a job's newest run failed or timed out
and has no retries left. `cron_skipped` fires when it was skipped or
missed. Both resolve when a later run finishes well. Rules can be switched
off and routed per channel like the others (ADR-014).

**Access.** Viewers see jobs, runs and output. Developers and up add,
change, remove and run jobs. A job runs with the service's secrets, as a
deploy does (ADR-031). Creating, changing, removing and running jobs are in
the audit log. Scheduled runs are not, since they are not anyone's action;
their history is the record of them.

**Where.** A Cron tab in the service panel. On the command line:
`slip cron add --schedule '0 3 * * *' web report -- ./report`, plus `set`,
`rm`, `run [--wait]`, `runs` and `logs`. `--wait` prints the output and
exits with the command's exit code, so a deploy script can use it. The API
is under `/api/v1/projects/{p}/services/{s}/crons`, with
`/api/v1/cron/preview` to check a schedule.

**How it runs.** It works like backups (ADR-012). slipd keeps jobs and
runs in Postgres, and puts each server's runs in its signed desired state:
a running run stays with the server that started it, and a job's first
queued run goes to the server its service is on. The agent runs them and
reports their status, with the output once they end. A container is
labelled with its run, which lets an agent that restarts pick up a run's
container where it left off, and remove containers of runs that were
cancelled meanwhile. The reconcile pass ignores these containers, since
they carry none of its labels.

## Consequences

- Jobs work in every app image, with no exec or shell needed, and do not
  depend on the live container being up.
- A run has the service's volumes. Two containers can then write the
  same files, which is no different from `docker exec`.
- A job is part of its environment. Preview and copied environments do
  not copy jobs, so a preview never sends the production newsletter.
- A run that finished while the agent could not report it, and whose
  container was removed, can run again after the agent restarts. That
  needs the agent to stop in a window of a few seconds.
- slipway.toml does not declare jobs yet; that is a later step.

## Alternatives considered

- **`docker exec` into the live container** (Coolify, Dokploy). It fails
  in shell-less images, and while the container is being replaced.
- **A cron service type** (Railway, Render). It needs its own build and
  deploy just to share an image and variables.
- **Catching up on missed runs.** Rejected as the default, for the reason
  above. It could become a per-job option.
- **Running cron in the agent with the schedule in the desired state.**
  Every agent would need the job list and clock agreement, and a run would
  not move with its service. A single scheduler in slipd keeps one record
  of every run.

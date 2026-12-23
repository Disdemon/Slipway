---
title: Cron jobs, shell and files
description: Run commands on a schedule, open a shell or a database console, and look at the files in a running container.
sidebar: { order: 12 }
---

## Cron jobs

Run commands on a schedule from a service's **More → Cron jobs**, or with `slip cron`. A service can have up to 20 jobs. Databases do not have cron jobs: their backups have their own schedule.

```sh
slip cron add --schedule '0 3 * * *' --timezone Europe/Berlin web report -- ./report
slip cron web                          # list the service's jobs
slip cron run --wait web report        # run it now; print its output and exit with its code
slip cron runs web report              # recent runs
slip cron logs web report              # the newest run's output; add a run number for another
slip cron set --disable web report     # change a job; --enable turns it back on
slip cron rm web report                # remove it; a run that is going is stopped
```

### Each run is a fresh container

A run gets a new container from the service's deployed image, with its variables (secrets too), volumes and private network. It has no published ports and no health check, and it is removed when the command ends.

So a job works while the service redeploys, and in images that have no shell. A plain command runs directly. A command with shell syntax (a pipe, `&&` or `$VARIABLE`) runs with `/bin/sh -c`.

### Runs wait for a pre-deploy command

A run that comes due while its service's [pre-deploy command](/guides/deploying/#pre-deploy-command) is running waits for it to end. This goes for scheduled runs, retries and **Run now**.

- If the command succeeds, the run starts on the new version.
- If it fails, the run starts on the old version, which keeps serving. On a first deploy there is no old version, so the run fails.
- If the job has waited as long as the command's timeout (10 minutes by default, at most 1 hour) for that deploy, its run starts anyway on the old version's image, with the newest variables, and later runs for the same deploy do not wait.

A waiting run is late, not missed. It does not alert, its `--timeout` counts from when it starts, and its history says what it waited for. It does count as still going: with `--overlap skip`, times that pass meanwhile are recorded as skipped, without an alert.

### Schedules

A schedule is five cron fields (minute hour day month weekday), such as `*/5 * * * *` or `0 3 * * MON-FRI`, or `@hourly`, `@daily`, `@weekly` or `@monthly`. It is read in `--timezone`, UTC by default. The dashboard shows the next runs as you type.

### Overlap, timeout and retries

- `--overlap` says what happens when a run comes due while the last one is still going:
  - `skip` (the default) records a skipped run.
  - `queue` starts it when the running one ends.
  - `replace` stops the running one and starts the new one.
- `--timeout` stops a run that goes too long (1 hour by default, from 1 minute to 24 hours).
- `--retries N` tries a failed or timed-out run again, up to 5 times, with waits that grow from 30 seconds to at most 10 minutes.

### History and alerts

Runs keep their trigger, try number, server, times, exit code and the end of their output for 30 days.

Slipway does not catch up on runs it missed while slipd was down. It records one missed run instead.

Two alert rules cover jobs: `cron_failed` (the newest run failed or timed out with no retries left) and `cron_skipped` (a run was skipped or missed). They go to your channels like other alerts. See [Logs, metrics and alerts](/guides/logs-metrics-alerts/).

Viewers see jobs and output. Developers and above add, change, remove and run jobs. Those actions are in the audit log. Scheduled runs are not, since nobody made them.

Copied environments and previews do not copy cron jobs.

## Shell

Open a shell in a service's running container from **More → Shell** on its page, with Ctrl+K, or with `slip shell`:

```sh
slip shell web                              # bash where the image has it, else sh
slip shell web -- rails db:migrate          # run one command; exits with its exit code
slip shell --console db                     # a database's own client, signed in
```

- After `--`, input piped to `slip` goes to the command.
- `--console` opens psql, mysql, mariadb, mongosh or redis-cli, signed in as the user Slipway made. The Database tab has a button for it.
- Add `--project P` and `--environment E` as for other commands.

### Who may, and what is kept

- Developers and above can open a shell. Viewers cannot. A member limited to some projects can only open them in those projects.
- A shell can print the container's environment, secrets included. Developers can already deploy code that does that.
- The audit log records who opened a session and how it ended. It also records each line typed, as best it can: backspace applies, arrow-key recall and Tab completion show as typed, and values that look like secrets are cut. At most 500 lines are kept per session.
- What the container prints is not kept.
- At most 32 sessions are open at once. A session with no input or output for 30 minutes is closed. Closing the tab hangs up the command.

See [Activity and audit](/guides/activity-and-audit/) for the log.

## Learn more

- [ADR-033: Cron jobs](/adr/0033-cron-jobs/)
- [ADR-032: Container shell](/adr/0032-container-shell/)
- [ADR-031: Teams and roles](/adr/0031-teams-and-roles/)

## Files

**More → Files** on an app's page shows the files in its running container. It opens in the app's first [volume](/guides/deploying/), or in the folder the app starts in.

- Click a folder to open it, and a text file to change it. `Ctrl+S` saves. Pictures are shown.
- **Upload**, or drop files on the list. Slipway asks before it replaces one.
- The menu at the end of a row downloads, renames, moves or deletes. A folder downloads as a `.tar.gz`.

### What stays

A line above the list says whether files there outlive a deploy. Files in a volume do. Everything else comes from the image, so the next deploy undoes changes to it: use that to try something out, and put what must stay in a volume or in the image. A file Slipway writes from a variable is changed in the app's settings.

If somebody, or the app, changes a file while you have it open, saving stops and asks what to do. Text you have not saved is still there when you come back from another tab.

### Limits

- The app must be running, and its image needs a shell and the usual small programs, as nearly every image has.
- You can do what the app's own user may do. A file that belongs to `root` in an app that runs as another user can often be read, but not changed.
- Text up to 1 MiB can be changed here, and files up to 256 MiB uploaded.
- An app that runs as several copies shows the first one's files.
- Databases have a **Data** tab instead.

Developers and above can use it. The audit log has who opened, downloaded or changed which file, but not what is in it.

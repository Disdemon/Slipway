# ADR-130: Alerts that arrive

- **Status:** Accepted
- **Date:** 2026-12-31

## Context

slipd sent an alert once, from the loop that looks for trouble. When the mail server or the
chat was away for that moment, nobody heard of it, and nothing said so. Trouble and a broken
network often come together, so this is when it mattered most. A channel that answered
slowly also held up the loop, and with it the cron jobs, whose runs were then "missed".

Looking at that loop showed more that could pile up or block: tables that only grow, a clean-up
of old backups that could run for hours, and a lock that `slipd keys rotate` relies on and that
was gone after Postgres restarted.

`slip` had the same habit: it said all was well, in a build pipeline too, when a service was
not deployed.

## Decision

### Each message is kept until it arrives

When an alert starts or ends, slipd writes down a message for each channel and each person's
device that wants it, together with the alert itself. Another loop sends them. One that fails
is tried again after 30 seconds, then 1, 2, 4, 8, 15 and 30 minutes: eight tries in about an
hour. Then it is given up, and the channel shows why. The messages are in the database, so a
restart or an upgrade of slipd loses none.

- **Every channel has its own queue.** A slow one delays only itself. Its messages arrive in
  the order things happened.
- **A channel that got a message does not get it again.** There is one exception: when slipd
  dies while sending, or the answer never came, it cannot know, and sends again. Twice is
  better than never.
- **An alert that ends before its message got through** is told once, as resolved, with when it
  started and that the first message could not be delivered. "Firing" an hour late, for
  something that is over, would send people looking. The resolved message is also sent when the
  first was given up, as the other side may have got it after all: an incident opened elsewhere
  has to be closed.
- **A rule that is switched off, or maintenance mode,** ends an alert quietly, as before. Its
  unsent messages go too.
- Alerts from before this version have no messages kept, so an upgrade sends nothing old.

### Work that can take long has its own loop

Cron jobs, sending, and the hourly clean-up each run by themselves. The clean-up of old
point-in-time recovery files stops after 1,000 per database or ten minutes, and goes on an
hour later.

### What is kept, and for how long

| What | Kept |
|---|---|
| Builds and deploys of a service | the newest 100 of each, and all of the last 90 days |
| The output of a build or a pre-deploy command | 90 days |
| The AI's diagnoses and plans for a service | the newest 100 of each, and all of the last 90 days |

Older ones are removed every hour, a few hundred at a time. Something else can keep them
longer: what still runs or waits, the last ten deploys that succeeded, what a rollback points
at, and the build of any image that is running or that a kept deploy names. The newest 100
alone would have been simpler, but a service that deploys 50 times a day would lose the marks
on its charts after two days.

### The lock that says slipd is running

`slipd keys rotate` must not run beside slipd, and knows by a lock in Postgres. The lock ends
with its connection. slipd now looks every five seconds whether it still has it and takes it
again. If the keys were changed in between, slipd stops, and systemd starts it with the new
ones. If only somebody else holds the lock, it says so in its log and goes on: an app should
not go unwatched because of a command that will be done in a moment.

### slip says when something did not work

- `slip up`, `slip compose up` and `slip templates deploy` end with an error when a service was
  not deployed. `slip up` removes nothing then, even with `--prune`.
- `slip up` follows the builds and deploys it started, as `slip run` does, unless `--detach`.
  It does not wait for a commit's CI, which may be the job it runs in.
- Waiting that ends before the deploy does is an error.
- A slipd that restarts during a deploy is asked again until the time is up.

### slip up sends what belongs to the source

This changes what [ADR-020](0020-slipway-toml.md) said about ignore files. All `.gitignore`
files count, from the repository's root down to each folder, as they do for git. A
`.slipwayignore` replaces those beside and above it. `.env` files stay behind unless a
`.slipwayignore` names them with a `!`, because they ended up on slipd and in images when only
the root's `.gitignore` named them. `node_modules` stays behind unless an ignore file brings it
back. Links that lead elsewhere in the repository are followed, and files that can be run stay
so when they come from Windows, where git's index knows it.

We kept our own small matcher instead of adding a package. A test compares it with git itself,
pattern by pattern.

## Consequences

- A pipeline that was green while a service was not deployed turns red. That is the point, and
  it is in the release notes.
- `slip up` takes as long as its builds. `--detach` gives back the old behavior.
- A service whose prebuilt output is ignored by git, such as `dist`, needs a line like `!dist/`
  in a `.slipwayignore`, if the ignore file is further up than the folder that is built.
- A channel that is broken for more than an hour still misses alerts. They stay in the inbox.

## Alternatives considered

- **Trying for a day.** An alert that is a day old is of no use, and the inbox has it.
- **A queue program beside Postgres.** One more thing to run and to back up, for a few messages.
- **Reminders while an alert is firing.** Useful, but another feature: this one is about the
  first message.

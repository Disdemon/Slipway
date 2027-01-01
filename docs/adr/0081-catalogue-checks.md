# ADR-081: Trying the community apps

- **Status:** Accepted
- **Date:** 2026-12-23

## Context

The 20 built-in templates are deployed every week (ADR-021). The community
ones, about 670, were converted by a program and never started: the Marketplace
said "not tested" of each. People could not tell one that works from one that
does not, and neither could we.

Testing each as a built-in one is tested, with a check written by hand and a fix
for every failure, is not possible for 670 apps that other people write.

## Decision

**A machine starts every community app every week, and the Marketplace says what
happened.**

- An app is deployed on a fresh server through DokForge's API, as a person would
  with only a domain and an email address. It **starts** if every deploy goes
  well within 8 minutes, its page answers with anything but a server error, and
  its services are still up 15 seconds later. Otherwise it **did not start**, with
  the first thing that went wrong.
- What the test machine or a registry ran out of (disk, downloads) is no result.
  The app keeps the one it had.
- A result belongs to the exact files that were tried, by their hash. When a
  template changes, its result no longer shows until it is tried again.
- The mark is **Starts**, not "Tested". That word stays with the built-in
  templates, whose check is written for the app. The app's page says that nobody
  tried more than that.
- An app that did not start stays in the list, last, with the reason: often it
  only needs a setting. The CLI still asks for `--untested`, since starting says
  nothing about whether to trust what an image does.

**Results are a file on a branch of their own.** CI writes `checks.json` to the
branch `catalogue-checks`, with one commit and nothing else, and `index.json`
says where it is. dokd fetches it with the catalogue every hour and keeps it in
memory. Other catalogues can have one too: the page then says whose word it is.
The address has to be on the catalogue's own server, and is not sent its token.

**Pull requests try up to 60 of the apps they change**, or three when they only
change the check. That neither fails the pull request for an app nor writes to
the branch.

**What the first run changed in the importers.** A service waits for the ones
its file lists under `depends_on`, since a server deploys one after another. The
first page of an app may take 5 minutes instead of 1. Of two databases with the
same password in the file, an address gets the password of the one it names. Two
apps that speak only WebSocket are checked by a connection. MongoDB 8.0 is
8.0.40, as older ones stop or crash on Linux 6.19 and newer. A secret that a
file has written out, the same for everybody, is made anew for each install.

**What the first full run changed** (2026-12-26: 616 of 668 started). What an
app's file leaves out or gets wrong is laid over it from
`catalogue/internal/convert/fixes.yaml`, like a Compose override file, so that
the next import keeps it. A MongoDB older than 5 becomes 7.0, as DokForge sets a
database up with a program those do not have. A Postgres that has to stream its
changes runs as the file has it, not as one of DokForge's databases, which do
not. A migration that becomes the app's own first step waits for what the
migration waited for. The page opened is the one at the app's own part of a
domain, as `dashboard.example.com`, where it has no other.

## Consequences

- A weekly run is about 23 jobs, at most 10 at a time. GitHub does not charge for
  them in a public repository.
- dokd makes one more request an hour, to where the catalogue already is.
- An app that asks for something only its user has, such as a key from another
  company, is tried with a made-up one. If it does not start, it gets no
  result, since that says nothing about the app.
- Some apps start and do not work. This does not find those.

## Alternatives considered

- **Results in `index.json`.** One request less, but a weekly commit to `main`
  that a person has to merge, and results that go stale in between.
- **Leave out apps that do not start.** They would vanish because of one bad
  day of a registry, and some work with a setting.
- **Count what people's servers report.** Real use says more, but DokForge sends
  nothing home.

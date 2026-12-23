# ADR-076: A readable dashboard and a live map

- **Status:** Accepted
- **Date:** 2026-12-23

## Context

Most of the dashboard's text was 12 pixels, some of it 10, in a gray that only
just passed for contrast. The project map said "Building #14" for as long as a
build took, and nothing of an app's visitors. On a phone the map was a list
without actions: restarting an app took three screens.

## Decision

**Text.** Small text is 13 pixels and nothing is under 12. Both are sizes of
the theme (`--text-xs`, `--text-2xs` in `web/src/index.css`), so pages say
which they mean, not how large it is. The grays for secondary text are lighter
in dark mode and darker in light mode: at least 5.3 to 1 on
pages, panels and raised surfaces.

**What a build does.** `slipd` reads it from the end of the build's log, which
agents already send while a build runs: the last BuildKit step that wrote
something and is not done, in words (`npm ci`, "Copying files", "Storing the
image"). It is `build.progress` in a service's view, only while it runs. The
agent and the protocol do not change, so it works with servers not yet
updated.

There is no percentage. A stage's "step 4 of 7" is shown as that: stages build
at the same time and one step can take most of the build, so a share of the
whole would be made up. The bar on a card only says that something moves.

**Visitors.** Above an app that gets requests, the map shows how many come in
a minute, over the last five minutes that are complete, and the share that
fails from 5% on. Dashes flow into the card, faster with more requests. It
uses the counts of ADR-073 and asks again every half minute while the page is
visible. Lines between services do not move: Slipway does not measure what
services ask each other, and would only be guessing.

**Trouble.** The map names what is wrong at its top, each name a link, and
tints those cards. With nothing wrong it counts what is building, starting and
waiting. An app that runs but fails 5% of its requests or more counts
as trouble there, not as "Running". A few services are shown larger than the
map's own size, up to 125%, so that the text can be read.

**Phones.** The list starts with how everything is, puts what fails first, and
gives each service the same menu as the map, with **Restart**. One that fails
says why and has **Logs** and **Restart** as buttons. The dashboard
can be put on a phone's home screen (`manifest.json`). It has no service
worker: without a connection there is nothing true to show.

All movement stops for people who ask their system for less motion.

## Consequences

- The list of services reads up to 32 KiB of log for each build that runs.
- A build tool that writes its log in another way shows "Building #14" and the
  time, without a step.
- **Restart** is the redeploy there already was, under the name people look
  for: fresh containers of the same version, which take over once healthy.

## Alternatives considered

- **The agent reports steps.** More exact, but every server needs an update
  first, for the same words.
- **An estimate from earlier builds.** Fair for a build like the last one, and
  wrong for the ones people watch: after a change to dependencies or a cleared
  cache.

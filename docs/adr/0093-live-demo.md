# ADR-093: The live demo is the dashboard on made-up data

- **Status:** Accepted
- **Date:** 2026-12-24

## Context

Someone who hears of Slipway can read about it, but to see it they need a server
and an install. The website shows a drawing of the canvas. ADR-046 planned a
recorded tour, which was never published: it needs an instance to record, is out
of date after the next change, and lets nobody click.

## Decision

**The website serves the dashboard itself, at `/demo/`, with made-up answers in
place of slipd's.** It is the same `App`, the same screens and the same styles.
Every screen gets its data from one object, `api` in `web/src/api.ts`. The demo
(`web/src/demo/`) replaces the functions of that object before the first screen
is drawn, and gives the page stand-ins for `EventSource` and `WebSocket`, so that
logs keep coming and the shell answers.

**What it shows is a small shop with a problem.** One app keeps running out of
memory since a colleague changed a setting; the assistant has found out why, and
its fix waits for approval. Deploys, builds, rollbacks, waiting changes, alerts
and the timeline follow what the visitor does. Charts, traffic and logs are
computed from the time, so they agree with each other and with the story. The
marketplace is the real one, written to files by `catalogue/cmd/demo-market`.

**It says that it is a demo**, in a strip above every screen that also holds a
list of things to try. What needs a server, such as adding one or sending a test
message, says that it is left out. Addresses of the made-up apps say that they
are made up instead of opening. Reloading starts over.

**It cannot reach a server.** Nothing in it makes a request except for its own
files, and the page's Content-Security-Policy allows no other.

**It cannot fall behind unnoticed.** The answers have the types of the calls, so
a changed answer does not compile. On every pull request that touches the
dashboard, `site/scripts/check-demo.mjs` opens every screen, on a computer and
on a phone, and does what the demo invites people to do. It fails on an error, on
a call without an answer and on a request that leaves the demo.

**The landing page shows pictures of it**, in place of the drawing. They are taken
when the site is built, dark and light, wide and for phones, so they never show an
old dashboard. A visitor's browser fetches only the one it shows.

**Links to its screens work** although GitHub Pages knows only files: the site's
404 page hands an address below `/demo/` to the demo.

## Consequences

- The website shows what is on `main`, which can be ahead of the last release.
- A new screen needs its answers in `web/src/demo/` before CI passes.
- Building the site needs the dashboard's packages, Go for the marketplace and
  Chromium for the pictures. Writing docs (`pnpm dev`) needs none of them.
- The simulation is only as true as we make it: it shows what the dashboard looks
  like and how it feels, not how fast a server is.
- `site/demo/record.mjs` is gone, and with it the video on the landing page.

## Alternatives considered

- **A shared instance on a real server.** It would be the real thing, but
  strangers could run code on it. It would need resets, limits and somebody to
  watch it, and it would be down some day.
- **Mock Service Worker**, which answers requests in the browser. It is made for
  this, but it needs a service worker on the site's address and answers by URL.
  Replacing one typed object is less code, and the compiler checks it.
- **The recorded tour**, or pictures. They show, but nobody can try anything.

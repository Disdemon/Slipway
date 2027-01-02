# ADR-046: The website, the demo recording and the five-minute measurement

**Status:** Accepted

## Context

Everything about DokForge was in a 600-line README and 45 decision records. There
was no page to send someone to, no way to see the dashboard without installing
it, and the install's speed was a claim nobody had measured.

## Decision

### One site, in the repository

**`site/` is an Astro site: a landing page, and docs built with Starlight.**
- The docs are Markdown under `site/src/content/docs/`: Start here, Guides,
  Operations and Reference. They are written from the README and the ADRs, in
  the README's voice, and say nothing those don't.
- The decision records stay in `docs/adr/`. `scripts/sync-adrs.mjs` copies
  them into the site at build time, under `/adr/`, rewriting their links.
- The CLI reference is generated from `dok`'s own help text
  (`site/scripts/cli-reference.sh`, `make site-cli`). CI regenerates it and
  fails if the committed page differs.
- Links in the docs are written from the site's root (`/adr/0012-databases/`)
  and get the base path at build time. `scripts/check-links.mjs` fails the
  build on a link to a page that does not exist.
- The **Site** workflow builds the site on every pull request that touches it
  and publishes it to **GitHub Pages** from `main`, at
  `https://disdemon.github.io/DokForge/`. A custom domain is `SITE_URL` and
  `BASE` in the workflow.

### The look

**DokForge's own palette: black, gray and white, in dark and light.**
- The accent is white on dark and black on light, on neutrals without a tint
  (changed 2027-01-01; it was harbour teal). Green, amber and red stay for
  status only.
- The site follows the system's setting, with a switch. The landing page and
  the docs share the reader's choice.
- The landing page draws the project canvas in HTML instead of showing a
  screenshot, so it stays sharp, needs no demo data and follows the theme.
  *(Since [ADR-093](0093-live-demo.md) it shows pictures of the live demo. They now
  carry the page: each main feature has a picture of the real screen, which opens
  that screen in the demo, and the picture of a shared link is made of one too.)*
- The site has the dashboard's letters, Inter and JetBrains Mono, from its own
  address.
- The copy names no other product.

### The demo recording

*Replaced by the live demo, [ADR-093](0093-live-demo.md); `record.mjs` is gone.*

**`site/demo/record.mjs` drives a running DokForge with Playwright and records
it.**
- It signs in through the form, then tours a project: the canvas, a
  service's deploys, logs, metrics and variables, a database, another
  environment, the activity timeline, servers, uptime, alerts and the command
  palette, with a caption for each.
- It only looks. It changes nothing, so it can run against any demo instance.
- It writes a WebM and a screenshot per scene, an MP4 when ffmpeg is
  installed, and with `--publish` copies the video into the site, where the
  landing page shows it.
- Run it again after the dashboard changes.

### The five-minute measurement

**`test/five-minutes/measure.sh` times a fresh server to a live app over
HTTPS.**
- On a new server it runs the installer as the docs say, makes the owner
  account, signs the CLI in, deploys `nginx` with a domain, and waits until
  the domain answers with a certificate `curl` trusts.
- It prints each stage's time and a JSON line, and fails over a budget (300
  seconds).
- The **Five minutes** workflow runs it on a new Hetzner Cloud server, with
  a token the maintainers add as the secret `HCLOUD_TOKEN`, and deletes the
  server and its SSH key afterwards, even when the run fails. It runs only
  when started by hand, since each run costs money.
- The site does not state a time until it has been measured.

## Consequences

- The docs live next to the code, so a change and its docs land in one pull
  request.
- The CLI reference cannot drift. The guides can: a reviewer has to check
  them against the change.
- The demo needs a demo instance with real projects to look good; the
  recording is only as good as what it records.
- The five-minute number depends on the provider, the region and Let's
  Encrypt, so each result records where it was measured.

## Alternatives considered

- **A separate website repository.** Docs and code would drift apart.
- **Docs in the README only.** It is already too long to find things in.
- **Recording the demo by hand.** It would be out of date after the first
  dashboard change.
- **Measuring the install in CI on every pull request.** Each run rents a
  server; running it by hand before a release is enough.

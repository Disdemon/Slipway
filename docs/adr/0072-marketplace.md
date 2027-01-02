# ADR-072: The marketplace

- **Status:** Accepted
- **Date:** 2026-12-23

## Context

Ready-made apps were a pop-up over a project (ADR-021, ADR-038): about 200
names with initials for logos, and a form. One could not tell what an app would
run before deploying it, had to have a project first, and often did not find
the app at all.

## Decision

**A place of its own.** `/marketplace` lists every template with its logo,
grouped by category, the tested ones first. The search also knows what an app
is for. Each app has a page with an address one can share: what it runs, how
the parts connect, which folders it keeps, its file, and a panel that deploys it
into a new project or an existing one.

**The parts are worked out, not written.** `Template.Parts` is read from
`dokforge.toml`: a part uses another when its variables or command refer to it.
So the map on the page is what will be deployed.

**A second source.** `catalogue/cmd/import-dokploy` converts Dokploy's
templates (MIT) with the rules that `import-coolify` uses, now shared in
`catalogue/internal/convert`. An app both have is taken from one of them.

**Left out rather than broken.** The importers refuse what would not run here,
with the reason in their reports. New reasons:
- A database that nothing in the app refers to. Compose finds it by a name that
  DokForge changes, so the app would not.
- A service that runs once and stops, since DokForge restarts what stops. When
  it runs the image of the service that waits for it, with no variables or
  volumes of its own, it becomes that service's pre-deploy command (ADR-048).
- An image that its registry no longer has.

**Every community app is deployed in a test,** without starting containers: each
must be accepted whole. That found apps whose parts wait for each other, such as
an app that needs its database's address while the database needs the app's
password. A password that two services share is now kept by the one that deploys
first, and a template with such a loop does not load.

**Images do not move by themselves.** A tag such as `latest` is pinned to its
digest at import.

**Logos are files beside the template,** SVG or PNG, at most 24 KiB. A
catalogue carries them in `index.json`. They are served from dokd at an address
with their hash, never from another site, so that opening the page tells nobody
which apps one looks at. An SVG is served with a policy that lets it run and
load nothing, and is only ever shown as an image. A server on v0.1.1 ignores
logos and loads the same catalogue.

This replaces ADR-021's choice of initials over logos.

## Consequences

- The catalogue goes from about 180 to about 550 community apps. They are
  checked to be accepted whole and to have images that exist, but nobody ran them:
  they stay marked Community, with a warning before the first deploy.
- `index.json` is 3.4 MB, 1.7 MB as sent. dokd fetches it every hour.
- Apps that need a Compose `entrypoint`, `user` or a volume shared by several
  services are missing. Among them are Supabase, Appwrite, Chatwoot, Penpot,
  Dify and Authentik.
- An app deployed from a template does not follow it afterwards.

## Alternatives considered

- **Logos from each app's site or a CDN.** Smaller, but it tells others what is
  being looked at, and does not work on a closed network.
- **Listing apps that do not run yet.** More names, but a click that fails costs
  more trust than a name that is missing.
- **Testing every app before listing it.** Twenty are deployed each week in CI;
  hundreds would take hours of machines per run. The mark says which is which.

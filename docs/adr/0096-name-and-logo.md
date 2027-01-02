# ADR-096: A team's own name and logo

- **Status:** Accepted
- **Date:** 2026-12-25

## Context

People run DokForge for a company, a client or a school, and want its dashboard
to carry their name rather than ours. Many tools of this kind keep that for a
paid plan.

## Decision

- An Admin sets a **name**, a **logo** and the **theme and accent members start
  with**, in Settings under Appearance. It is part of DokForge, not of a plan.
- They are on every page, on the browser's tab and on the **sign-in page**, so
  anyone can read them: `GET /api/v1/brand` and `GET /api/v1/brand/logo` need no
  sign-in, and the session's answer carries the name. Settings says so.
- **A member's own theme wins** over the team's (ADR-095).
- **The logo is stored in the database** (table `brand`), at most 512 KB, so it
  is in DokForge's own backup and needs no storage. What kind of picture it is
  comes from looking at it, never from what the browser says. An SVG may hold
  scripts: it is served with a policy that runs and loads nothing.
- Nothing asks for a "made with DokForge" line. The trademark note still holds:
  a changed DokForge may not be passed off as ours.

## Consequences

- Alert emails, status pages (which have a name and logo of their own) and the
  command line still say DokForge.
- The logo has one picture for dark and light. A dark one on a transparent
  background is hard to see in dark mode.

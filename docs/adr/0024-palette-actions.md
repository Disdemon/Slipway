# ADR-024: Actions in the ⌘K palette

**Status:** Accepted

## Context

The palette ([ADR-008](0008-control-center-auth-and-events.md)) finds any
service, server, domain or page. Its Redeploy and Build rows only opened the
service page with that page's confirm dialog, and it offered nothing else
to do. The spec asks for "deploy, roll back, restart" from the keyboard.

## Decision

**Service actions only.** Each service has rows for what can be done to it:
Redeploy (also found by "restart"), Build for git services, Roll back to
the previous deploy, Back up for databases, and Diagnose with AI when the
service is failing. Tab jumps, creating things and switching environments
stay out for now.

**Confirm in the palette.** Picking an action shows what it will do
("Roll back shop/web to deploy #41?"), ↵ runs it, and the palette says how
it went, with ↵ again to open the service. Esc steps back to the list.
Roll back picks the newest deploy that succeeded before the current one,
skipping the one the current deploy already rolled back to. An action that
can't run says why there (no backup bucket, no API key, no earlier deploy),
not after a round trip to another page.

**Recent and this page first.** With nothing typed, the palette lists what
was used last (kept in the browser), then the service or environment on
screen, then everything else.

**One flat list.** Every action is its own row ("Roll back shop/web"),
matched by the same fuzzy search as everything else, so "rb web" finds it.
Tab on a service row shows only that service's rows; Backspace goes back.

## Consequences

- The service page no longer reads `?do=` from the URL.
- Recent items live in the browser's local storage, so they are per
  browser, not per account.

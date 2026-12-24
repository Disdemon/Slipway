# ADR-091: The dashboard's menus, tabs and dialogs are Base UI's

- **Status:** Accepted
- **Date:** 2026-12-24

## Context

ADR-088 says ready-made first. The dashboard's menus, tabs and dialogs were
our own, and lacked what a library gives for free: a menu could not be used
with the arrow keys, tabs neither, and a click beside a dialog threw away what
somebody had typed in it.

The dashboard was also one file of 1,074 kB, which `slipd` sent as it was, not
compressed. Opening the sign-in page loaded all of it.

## Decision

**Base UI** (`@base-ui/react`, MIT) does the focus, the keys and the placing of
menus, tabs and dialogs. It has no look of its own, so ours stays, and it is
used in `web/src/ui.tsx` only: the pages use the same `Menu`, `Tabs` and
`Modal` as before.

- An item closes its menu, unless it says `stay`.
- A click beside a dialog closes it, but not once something was typed. Escape
  and the close button always do.
- The command palette is a dialog like the others.

**Each page is a file of its own**, loaded when it is opened
(`web/src/pages/index.ts`). The rest are fetched a few seconds after the first
page is there, so that going to them does not wait. After an upgrade, an open
dashboard that asks for a file that is gone loads itself again, once.

**`slipd` compresses the scripts and styles**, each once, with Go's own gzip.

## Consequences

- Home needs 247 kB of files where it needed about 1.2 MB.
- Base UI adds about 55 kB of that, compressed. Splitting the
  pages and compressing save many times that.
- The content security policy stays as strict as it was: the parts used here
  add no inline styles. Base UI's select, scroll area and password field do,
  and would need a nonce first.

## Alternatives considered

- **Radix UI, React Aria.** Both would do as well. Base UI was the shortest way
  here: one package without a look, whose parts are close to the ones there
  were.
- **A kit with a look**, such as MUI or shadcn/ui: it would replace a design
  that is already there.
- **The browser's own `<dialog>` and popover**: `<dialog>` is what there was. It
  does not place a menu or move through one with the arrow keys.

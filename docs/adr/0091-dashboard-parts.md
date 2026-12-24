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

## The second half: data, editors, logs and types

Each page fetched for itself and forgot on leaving, code was typed into plain
text boxes, a long log was thousands of elements, and the shapes of the API
were written out a second time by hand.

**TanStack Query keeps what was fetched** (`web/src/live.tsx`). Going back shows
it at once and fetches again. A change on the event stream fetches again what is
on screen and marks the rest stale; it is not narrowed by project, because a
server's events name none. Nothing retries by itself or refetches when the
window gets the focus. The cache is emptied when the session ends or another
member signs in. A secret, or a read that does something, is not kept.

**CodeMirror writes code** (`web/src/Editor.tsx`), fetched when an editor is
first shown; a plain box that keeps what is typed stands in until then. It
lives in a shadow root, where its styles are adopted stylesheets, which the
content security policy allows as it is. Tab moves on, as in a text box.

**TanStack Virtual draws the lines in view** of the three logs, so the project's
live log now holds 20,000 lines instead of 3,000.

**openapi-typescript makes `web/src/api.gen.ts`** from
`internal/api/openapi.json`, types only, and CI fails if it is not current.
`web/src/api.ts` takes a type from it where the document says as much as the
dashboard relies on. It needs TypeScript's library, which TypeScript 7 no
longer has, so `web/.pnpmfile.cjs` gives it version 5.9 of its own.

### Consequences

- What a form starts from may be from an earlier visit for a moment. The form is
  made again if the first fresh answer differs.
- The editor is about 130 kB compressed, on top of the first page only once one
  is shown. The first page grew by about 10 kB.
- The browser's own find, and selecting a whole log, reach only the lines in
  view. The live logs have search and **Copy all**; the stored ones have search.
- Many types stay written out, because the document says less than the server
  does: most sets of values are plain `string`, a time that may be left out is
  marked as possibly `null`, and a shape that is also sent in a request has no
  required fields.


# ADR-095: Themes, an accent, text size and a clock of your own

- **Status:** Accepted
- **Date:** 2026-12-25

## Context

The dashboard had one look, dark or light, kept in the browser (ADR-047).
People look at it all day, on very different screens and with very different
eyes, and most tools like it let them choose more.

## Decision

- **Eight looks, each dark and light:** DokForge's own (still the default),
  Slate, High contrast, and Nord, Catppuccin, Rosé Pine, Solarized and
  Everforest. The last five are other people's palettes under the MIT license,
  credited in `web/src/looks.ts`. Gruvbox is left out: its repository has no
  license file.
- **An accent** replaces the look's own on buttons and what is selected.
- **Text size and spacing.** Every length in the dashboard is made of the
  page's font size and one spacing unit, so two numbers change all of it.
- **The clock:** 24 hours, AM and PM, or as the browser has it.
- **On the account, and in the browser.** `users.prefs` is a JSON object that
  only the dashboard reads: `PATCH /api/v1/prefs` sets what it names, null
  removes it, 64 KiB at most. The browser keeps a copy, so the page starts out
  right before the account is asked, and so does the sign-in page. The width of
  the panel stays in the browser: it is of a screen, not of a person. This
  replaces ADR-047's choice to keep light or dark in the browser only; someone
  with a wall screen can leave the mode on "System" there.
- **A look is a dozen colours a side.** `varsOf` in `web/src/looks.ts` mixes the
  rest and moves text away from its surface until it can be read.
  `web/scripts/check-looks.mjs` runs in CI: 4.5 to 1 for text (7 to 1 in High
  contrast) and 3 to 1 for marks, for every look, side and offered accent.

## Consequences

- A new look is one entry in `looks.ts`; the check says whether it can be read.
- An accent someone types may be shown a little lighter or darker than typed.
- The terminal stays dark in every look.
- Changing a preference is not in the audit log: it changes nothing for anyone
  else.

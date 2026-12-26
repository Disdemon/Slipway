# ADR-094: Pages fill the window, and an open app sits beside the map

- **Status:** Accepted
- **Date:** 2026-12-25

## Context

Most pages stopped at 1,024 pixels, in the middle of the window. On a monitor
2,560 pixels wide that left more than half of it empty, while the content went on
below the fold. An open service covered the right of the map at one fixed width,
with no way to give its logs or tables more room.

## Decision

**Every page uses the window.** From 1,792 pixels a page shows two things side by
side where a smaller window shows one below the other: what needs someone and the
servers beside the projects, alerts beside the rules that raise them. Only prose
keeps a width, since long lines are hard to follow. What comes first on a phone
still comes first.

**An open service takes its place beside the map** instead of covering it, and the
map makes itself fit what is left. The panel's edge can be dragged, or moved with the
arrow keys, and a double click puts it back. A button in its header opens it as a
full page, and so does dragging it nearly all the way across. If less than 240 pixels of the map would
remain, as on a phone, the panel covers it.

**What is inside the panel follows the panel's width**, not the window's (CSS
container queries), so a narrow panel on a wide monitor is laid out like a small
window.

**The width and the choice of a full page are remembered in the browser**
(`web/src/prefs.ts`): the right width on a monitor is wrong on a laptop.

## Alternatives

- **A wider fixed width.** Moves the problem to the next larger monitor.
- **A splitter library.** They divide a box in percentages; this one needs pixels, a
  point where it becomes a full page, and little else.
- **A separate address for the full page.** A link would then decide for the person who
  opens it how their dashboard looks.

## Consequences

A new page has to be looked at at 390, 1,440 and 2,560 pixels. The layouts that
change at 1,792 pixels use the `3xl` breakpoint in `web/src/index.css`.

# ADR-112: Every screen is checked for everyone, in three browser engines

**Status:** Accepted

## Context

The live demo ([ADR-093](0093-live-demo.md)) is opened screen by screen on every change,
which finds pages that break. It said nothing about people who use a keyboard or a screen
reader, and it only ever ran in Chromium. Nobody had tried DokForge in Firefox or Safari.

A first run of [axe](https://github.com/dequelabs/axe-core), a widely used accessibility
checker, found 1,007 places on 89 screens, from about fifteen causes. The map's cards were
buttons with buttons inside, filters had no names, rows of the audit log only answered to
a mouse, and labels said something else than the text on screen. Every browser tab was
called "DokForge", so three of them could not be told apart.

## Decision

**axe runs on every screen the check opens**, on a computer in dark and a phone in light,
and on what opens on top of a screen: search, menus and dialogs. Anything it finds for the
WCAG levels A and AA fails the build. There are two exceptions, both in
`site/scripts/check-demo.mjs`: the small arrow of a log line, since a click anywhere on the
line does the same, and the invisible focus guards of Base UI.

**The same check runs in Firefox and in WebKit**, the engine of Safari, through Playwright.
They run side by side after the build, and the website is not published if one fails.

**The tab says what is open**, most telling part first, as a narrow tab cuts off the rest:
unread messages, the app with its state unless it runs well, the project, and the
dashboard's own name. The check fails when two pages share a title, or when a page does not
have exactly one main heading.

**A card on the map is a plain box** with two buttons side by side: one that covers it, for
the keyboard and screen readers, and its menu. The pointer goes through the first to the
card, which it also drags.

## Consequences

- A new screen needs a title in `web/src/TabTitle.tsx`, and labels that contain the text
  they stand for.
- axe finds what a program can find. It does not say whether a screen makes sense when it is
  read aloud; that takes a person with a screen reader, and nobody has done it yet.
- WebKit on Linux is not Safari on a Mac or an iPhone. It catches most differences, not all.
- The sign-in screens are not in the demo, so this check does not see them.

## Alternatives considered

- **A linter for the source.** It sees one component at a time, not the page they make.
- **A hosted service that runs real browsers and phones.** Closer to the truth, but it costs
  money and sends every change to a third party.

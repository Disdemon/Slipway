# ADR-097: Home is arranged by who looks at it

- **Status:** Accepted
- **Date:** 2026-12-25

## Context

Home shows what needs someone, the projects, the servers and what happened
last (ADR-074), in an order that suits most people. Who runs one shop wants its
request chart on top; who runs forty wants none of the project cards.

## Decision

- **Arrange** on Home makes its panels move, grow and go away, by mouse or
  keyboard. **Add** lists what else can be there: a card for a project or an
  app, and the request, response time, CPU, memory and network charts of apps
  and servers. The same charts have a pin on their own pages.
- **What needs attention cannot be taken off**, only moved.
- The order is one of the member's preferences (ADR-095). An Admin can make
  theirs the **team's order**, for who has not arranged their own. The server
  leaves out what a member cannot reach, names included.
- **Nobody has to.** Without an order Home lays itself out as before, and
  arranging starts from exactly that.
- A panel is **as tall as what is in it** until somebody pulls its lower edge.
  Panels with nothing to show take no room.
- **Under 1150 pixels** panels stand below each other, in the same order;
  arranging needs a wider window.
- We use [react-grid-layout](https://github.com/react-grid-layout/react-grid-layout)
  (MIT) rather than a grid of our own. It loads only for who arranged Home.

## Consequences

- An app or server that is deleted leaves a note with a button to remove it,
  because who pinned it may wonder where it went. In the team's order it is
  only left out.
- One order serves all wide windows, so what fits a laptop well can look loose
  on a large monitor.

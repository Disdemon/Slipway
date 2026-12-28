# ADR-110: An app opens on how it is doing

- **Status:** Accepted
- **Date:** 2026-12-28

## Context

An app's page opened on its deployments. For an app that runs well that is a
list which rarely changes. For one that is broken it was misleading: the version
that crashed had a green "Active", and the fix waiting for approval was on
another page. Databases already open on an overview (ADR-100). The project map
showed only this moment, so a card looked the same whether an app had been
steady for an hour or failing for ten minutes.

## Decision

- Apps get an **Overview** tab, and open on it. File storage and services that
  run once still open on their deployments: they have no visitors, and what
  matters about them is whether the last run worked.
- **Broken comes first.** While an app is broken, the page starts with a plan
  that waits for approval, then what changed last, then the last lines it wrote.
  Otherwise it starts with the last 24 hours.
- **The version that does not work is red**, not green, wherever it is listed.
  Only the version before it shows Roll back at all times; the others show it
  when the pointer or the keyboard is on them.
- The numbers are those the Metrics tab has. Nothing new is counted or stored,
  and there is no new endpoint.
- An app without visitors shows CPU, memory and restarts in place of requests.
- **Cards on the map have the last hour along their foot**: requests if the app
  has visitors, else CPU. Each is drawn against its own highest value, so it
  says whether something changed, not how much two apps differ.
- **How much apps send each other** shows for the app someone points at or has
  open. All amounts at once buried the map; the moving lines stay.
- While a fix waits for approval, it is the one bright button: Deploy steps back,
  and Diagnose and the memory settings are left out of the banner.
- A bar of requests leaves out a kind that is under 1% of it. Drawn at the least
  width that can be seen, one failure in thousands looked like many. The tooltip
  and the Failed figure have the exact number.

## Consequences

- An open page asks for a day of traffic and metrics each minute, and an open
  map for an hour of metrics each minute.
- Links to an app without a tab now show the overview. Those that mean the
  deployments have always named them.

## Alternatives considered

- **Opening on Metrics.** It has the numbers, but not where the app is, what it
  works with or what to do when it is broken.
- **One scale for all cards of a map.** The busiest app would flatten every
  other line.

# ADR-099: One page with everything, and filters that are kept

- **Status:** Accepted
- **Date:** 2026-12-25

## Context

The dashboard is by project. "Which domain's certificate runs out", "what
failed today" and "what is not backed up" are questions about all of them, and
meant opening each app in turn.

## Decision

- A page, **Everything**, lists all apps, domains, deployments and backups a
  member can reach, one tab each.
- **Filters are in the address**: a project, production or not, a status and
  words. So they can be linked to, and the back button works. **Saved filters**
  are a name and such an address, on the member's account (ADR-095), and are
  found in the search too.
- Apps are the list of ADR-098, with its columns and its actions for several.
- Domains join what is known already: their uptime check, their certificate's
  last day and, for admins, their DNS record.
- **Backups open by app**, not by run. Runs only say what happened; the
  question is what did not. Every app with a database or volumes has a line,
  with a warning if nothing is scheduled or the last one failed. Previews are
  left out: what they keep goes with them.
- `GET /api/v1/deploys`, `/backups`, `/backups/newest` and `/requests` answer
  for all reachable projects in one query each, with the filters applied by
  Postgres. A build that made no deploy, because it failed or is under way, is
  among the deploys.
- As in the timeline (ADR-043), only admins see who deployed.

## Consequences

- Pages go by time: `before` is the last line's time.
- A saved filter for a project that is gone finds nothing until it is removed.

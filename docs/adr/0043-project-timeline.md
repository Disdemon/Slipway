# ADR-043: The project timeline and chart markers

**Status:** Accepted

## Context

The spec lists "a change timeline per project (deploys, config edits,
alerts), with deploy markers on charts". When something breaks, the first
question is "what changed?". DokForge knew, but spread over five places:
- the deploys of each service;
- the audit log, which only admins see and which records requests, not
  what they changed;
- alerts, backups, cron runs and AI plans, each on its own page.

The charts showed a spike, but not the deploy one minute before it.

- **Railway** shows a project's activity feed and marks deploys on its
  metrics charts.
- **Coolify** and **Dokploy** list each app's deployments; nothing joins
  them with alerts or settings changes, and their charts have no markers.

## Decision

### What the timeline shows

**Changes and breakages, not every request.**
- **Changes:** deploys, rollbacks (by hand or automatic), settings changes that
  deploy nothing, scaling, restores, AI plans that ran, and other changes
  people make (cron jobs, public database access, environments, Compose
  stacks, templates and so on).
- **Breakages:** alerts, from when they fired until they resolved; failed
  backups, drills and base backups; and cron runs that failed, timed out or
  were missed.
- Sign-ins, secret reveals and read-only requests stay in the audit log.

**What changed, never values.** Each deploy and change records a short list
of what it changed, computed when it is saved by comparing the service
before and after:
- "image 1.27 → 1.28" (just the tags when the repository is the same);
- "set variable DATABASE_URL, MODE", "removed variable DEBUG";
- "set secret STRIPE_KEY";
- "replicas 2 → 3", "memory 512 MiB → 1 GiB";
- "added domain shop.example.com", "branch main → release", "pinned to fra-2";
- "backups off → daily".

A variable's or a secret's value never appears, so the timeline can be shown
to every member. A deploy made because a referenced service changed (ADR-010)
says "values from db changed" and names the variables whose resolved values
changed.

**Who and from where.** Each deploy and change records the person (by email,
with the API token's name if one was used) and the address. AI plans record
"AI plan #N, approved by …". Automatic rollbacks record no one: DokForge made
them. Only admins see who and from where, as with the audit log.

### Where it is stored

Nothing is copied. The timeline is a query over what DokForge keeps anyway:
- deploys gain `changes`, `actor` and `actor_address`;
- a new `config_changes` table holds changes that deploy nothing;
- alerts, backups, cron runs, AI plans and an allow-list of audit actions
  are read where they are.

Each source is queried with the filters and the limit, then merged newest
first. Deleting a service deletes its deploys and changes; its alerts and
audit entries stay.

### Where it shows

- **The project's Activity tab** is the timeline, for every member who can
  see the project. Before, it was the admin-only audit log.
  - Filter by service, environment and time, and show everything, changes
    only, or problems only. Events are grouped by day.
  - Each event links to its service's tab: Deployments, Settings, Backups,
    Cron or Logs.
  - Admins see who and from where, and can open the raw audit log.
- **Service charts** draw a dashed line at each deploy, rollback or change,
  and a red band while an alert was firing. The legend names both. Hovering
  a minute lists what happened then and what changed. A failed deploy's line
  is red.
- **Server charts** draw the same for every service on the server, named.
- **The Deployments list** shows what each deploy changed.
- `dok timeline [--project P] [--environment E] [--service S] [--since 24h]`.
- MCP `get_timeline`, so an assistant can ask what changed before something
  broke.

API:
- `GET /api/v1/projects/{project}/timeline`, with `environment`, `service`,
  `since`, `before`, `range` and `limit`. Pages go back with `before`.
- `GET /api/v1/nodes/{id}/timeline?range=`, for a server's charts. A member
  limited to some projects sees only theirs.

## Consequences

- "What changed?" has one answer, for everyone, next to the chart that
  shows the problem.
- The change list is computed once, when the change is saved. Deploys and
  changes saved before this have none, and show as "Deploy #N".
- Settings that live outside the service (for example environment-wide
  preview settings) appear through their audit action, without a list of
  what changed.
- The timeline reaches back as far as its sources do. Deploy records and
  changes are kept; image cleanup (ADR-025) removes images, not records.
  Resolved alerts, cron runs, expired backups and audit entries go when their
  own retention ends.

## Alternatives considered

- **An events table written on every change.** One more copy to keep in step,
  and every new feature would have to remember to write to it. Reading the
  records DokForge already keeps cannot drift from them.
- **Show the whole audit log to everyone.** It has sign-ins, addresses and
  secret reveals, and records requests, not what changed.
- **Diffs with values for admins.** Secrets would then sit in one more
  place. Names are what an investigation needs. The values are one click
  away for those allowed to reveal them.

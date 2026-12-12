# ADR-031: Teams and roles

**Status:** Accepted

## Context

Slipway had one account, the owner made at setup (ADR-008). Anyone else on
the team shared it or used one of its API tokens, so the audit log
(ADR-028) could not say who did what, and everyone could do everything:
remove a server, read every secret, change the upgrade channel. Dokploy,
Coolify and Railway all have members with roles; a team picking a platform
expects them.

## Decision

**Four roles, one per member, for the whole team.**

| Role | Can |
|---|---|
| Owner | Everything, including managing Admins. Exactly one, made at setup. |
| Admin | Run the place: servers, members (Developers and Viewers), settings, GitHub, backups, AI, alerts' channels, upgrades, the audit log, deleting projects, reading secret values. |
| Developer | Ship apps: create projects, environments and services; deploy, build, roll back, restart; set variables and secrets; see logs and metrics; ask the AI why something failed. |
| Viewer | Look: services, deploys, logs, metrics and alerts. Changes nothing. |

The roles are ranked (owner 4, admin 3, developer 2, viewer 1), and every
API route names the lowest rank it needs: signed in, view, deploy or admin.
One wrapper, `allow`, sits between authentication and the handler, so a
new route without a level does not compile into the table, and the test
`TestRolesOnRoutes` walks every route with each role. A refused request is
403 with a sentence that says which role it needs. The dashboard hides what
a member's role cannot do, but the server is what decides.

Only the Owner adds, changes or removes Admins; Admins manage Developers and
Viewers; nobody changes the Owner or themselves through the member routes.
The database keeps one owner with a unique partial index.

**Project limits.** An Admin can limit a Developer or Viewer to chosen
projects (`member_projects`). To a limited member, other projects do not
exist: lists leave them out, live events about them are dropped, and their
routes answer 404 "project X does not exist" rather than 403, so the names
of other projects do not leak. A limited member cannot create projects,
since they would not reach the new one. Admins and the Owner always reach
every project. Removing a project removes it from every limit; a limit with
no projects left is refused when it is set.

**Joining: an Admin sets a temporary password.** Adding a member makes the
account at once, with a password the Admin hands over (the dashboard and
`slip members add` make one and show it once). At their first sign-in the
member must choose their own before anything else: until then every route
but the session, sign-out and change-password ones answers 403 with
`"gate": "password"`, and the dashboard shows only the change-password
screen. Resetting a member's password does the same again, and signs them
out everywhere and revokes their API tokens. There are no invite links or
emails: Slipway may have no email set up, and a link is one more secret to
leak.

**Secrets.** Developers set secrets but cannot read them back. The API
never returns a secret's value, only that it is set; the two ways out,
`slip eject --with-secrets` and downloading a database backup, need an
Admin. Developers still deploy with them, so this
keeps secrets out of screenshots and laptops rather than out of a hostile
Developer's reach: a Developer can deploy code that prints its environment.

**Two-factor.** Each member chooses (ADR-022). An Admin who has two-factor
on can turn on "Require two-factor sign-in for everyone"; then a member
without it gets 403 `"gate": "totp"` on everything but setting it up, and
the dashboard walks them through it before anything else. `slip login`
refuses with a pointer to the dashboard while a member is gated. An Admin
can reset a member's two-factor when they lose their phone and recovery
codes.

**Audit.** Adding, changing, resetting and removing members, changing one's
own password and the team rule are audited (`member.*`,
`auth.password.change`, `team.settings.set`), so the log names the person.

## Consequences

- The audit log and the dashboard's "Seen" column now mean a person, not a
  shared account.
- Every new API route must name a level; the route test fails otherwise.
- `slipd admin create` still makes only the owner. `slipd admin password`
  resets anyone's password from the server's shell.
- Downgrading past migration 0021 deletes every member but the owner.

## Alternatives considered

- **Roles per project.** Railway-style per-project roles are more flexible,
  but most small teams want one role each; limits cover "this contractor
  only sees the shop". Per-project roles can come later on the same tables.
- **Invite links.** Need a public URL or email, and expire awkwardly;
  an Admin-set temporary password works on a server with neither.
- **Developers read secrets.** Simpler, but secrets then end up in
  screenshots and terminals of everyone who deploys.
- **Two-factor required by default.** Safer, but locks out a team that has
  not set it up on the day they upgrade; the rule is one switch away.

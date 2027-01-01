# ADR-039: AI actions

**Status:** Accepted

## Context

ADR-013 made the AI read-only: it explains a failure and suggests a fix
in words, and a person makes the fix. The spec's next step is an AI that
*acts*, under guardrails:

- **Railway** has an agent that can change services, with no policy
  layer beyond the member's own permissions.
- **Coolify** and **Dokploy** have no AI that acts.

An AI that can redeploy production at 03:00 is useful only if teams can
trust it. That means four things:

- it can do little harm;
- someone decides what it may do without asking;
- every action is recorded;
- every action can be undone.

## Decision

**Plans, not chat.** After a diagnosis succeeds, DokForge asks the model a
second question with a JSON schema (structured outputs): *the smallest plan
that fixes what you found*, as at most five steps. The diagnosis itself
stays read-only, and keeps its prompt and redaction (ADR-013). The plan is
stored, shown under the diagnosis, and moves through these statuses:

- `proposed` → `running` → `succeeded` or `failed`
- `proposed` → `denied` or `expired` (after 24 hours)
- `succeeded` or `failed` → `undoing` → `undone`
- `blocked` when a policy turns one of its steps off
- `no_action` when nothing DokForge can do would help (a code fix, say)

**Reversible tools only.** The AI may propose five tools:

| Tool | What it does | Undone by |
|---|---|---|
| restart | redeploy the service as it is | — |
| roll back | to a named deploy or the last good one | rolling back to the deploy before |
| scale | 1–10 replicas | scaling back |
| set a variable | set one plain variable | setting the old value, or removing it |
| remove a variable | remove one plain variable | setting the old value |

It never deletes anything, never opens a shell, and never touches secrets or
`DOKFORGE_` variables. Destructive fixes stay in the diagnosis's text, for a
person to make.

Each step is checked against the environment before it is kept:

- the service exists;
- the deploy to roll back to succeeded;
- databases and services with volumes are not scaled up;
- the key is not a secret.

Steps that fail a check are dropped, and the plan says which and why.

**Policies.** Without a policy, the spec's default applies: outside
production the AI acts on its own; in production a person approves.

Admins can add policies. Each one names a mode (`auto`, `approve`,
`off`) and may narrow it to:

- a project;
- an environment;
- some of the tools;
- days of the week and a time window, in a time zone.

For example: "may restart in production, Monday to Friday, 09:00–18:00,
without approval".

When more than one policy matches, the most specific wins: project, then
environment, then tools. Of equally specific policies, the strictest wins.

A plan runs on its own only if every step is `auto`. Policies are checked
again when a plan is approved and when it starts, so a policy added later
still holds.

**Rate limit.** At most 6 plans may run without approval per environment
per hour. Past that, plans wait for a person.

**Alerts investigate.** When an alert about a service fires and an AI
provider is set, DokForge starts a diagnosis at once. Its plan carries the
alert's number. The notification says the AI is investigating and links to
the service's Diagnosis tab. At most 10 investigations start per hour, to
bound what the model costs.

**Approval.** People approve in three places:

- the dashboard, on the diagnosis;
- an **Approvals** inbox, with a count in the sidebar;
- `dok ai approve`.

Approve, deny and undo need the Developer role on the plan's project:
the same people who could take the steps by hand. Slack buttons can come
later.

**Audit and undo.**
- Each step is written to the audit log (ADR-034) with actor kind `ai`,
  as `ai:<who approved>` or `ai:policy #N`.
- Undo runs the steps' inverses newest first, as the person who asked,
  and is audited too.
- After the steps, DokForge waits for the deploys they made and records
  whether each passed its health check. A failure offers undo.

## Consequences

- The model is asked twice per diagnosis. The second question is short, but
  it is a second bill.
- A plan approved in production runs with the approver's authority, and the
  audit log shows both the AI and the person.
- Policies are global rows, not per-project settings. A project's members
  see the policies that apply to them; only Admins change them.
- Plans are not a general agent. Tools beyond the five need their own
  undo, checks and ADR.

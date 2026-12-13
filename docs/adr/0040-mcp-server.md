# ADR-040: MCP server

**Status:** Accepted

## Context

The spec (§06) asks for an MCP server: "deploy and inspect from Claude
Code, Cursor or any agent". Developers already ask agents to ship and debug
their code. Without an MCP server, an agent has to shell out to `slip`, or
be told what is on the platform.

- **Railway** and **Vercel** ship MCP servers. They act with the user's
  full account, and read-only is the only limit.
- **Coolify** and **Dokploy** have none.

An agent with the user's full rights can do anything the user can, at the
agent's speed. ADR-039 already answers "what may an AI do without
asking?" for Slipway's own AI. Agents should get the same answer, not a
second one.

## Decision

**Two transports, one set of tools.**
- `slip mcp` serves MCP over stdio, for an agent on the user's computer:
  `claude mcp add slipway -- slip mcp`. It acts with the CLI's sign-in, or
  with `$SLIP_TOKEN`.
- slipd serves the same tools at `/mcp` over Streamable HTTP, for agents
  elsewhere. Each request carries an API token as `Authorization: Bearer`,
  and a request without one gets 401. Sessions are stateless: each request
  builds the tools for its token. Signing in to claude.ai connectors with
  OAuth is left for later.

**Tools call the public API.** Every tool is a call to Slipway's own REST
API with the agent's token. `slip mcp` sends it over HTTP. `/mcp` hands it
to the API handler in the same process, with the caller's address. So
everything that guards the API also guards the tools:
- the member's role and project limits (ADR-031);
- the token's scope (below);
- the audit log, which records each call.

There is no second permission model to drift.

**The tools.**
- Read: `list_projects`, `list_services`, `get_service`, `list_deploys`,
  `get_logs`, `get_metrics`, `list_alerts`, `list_uptime` (ADR-041), `list_templates`,
  `list_backups`, `list_plans`, `get_plan`.
- Change: `restart_service`, `rollback_service`, `scale_service`,
  `set_env_var`, `unset_env_var`, `deploy_image`, `diagnose`,
  `deploy_template`, `backup_now`.

Read tools carry `readOnlyHint`. When the token cannot write (a Viewer, or
a read-only token), the change tools are left out of the list altogether.

Some things are left out on purpose:
- No tool deletes a service, a database, a volume or a backup.
- No tool restores a backup or reads secret values.
- No tool approves, denies or undoes a plan.
- No bulk operations.

**Changes are plans.** The service-changing tools are restart, roll back,
scale, set or remove a variable, and `deploy_image`. They do not act
directly. Each one calls `POST /api/v1/projects/{p}/ai/plans`, which records
an ADR-039 plan for the person the token belongs to. The plan's steps are
checked as the AI's are: the service exists, no secret is touched, and the
tool's arguments fit.

The policies then decide, as for any plan:
- Outside production a plan usually runs at once.
- In production it waits for approval, unless an Admin's policy allows it.
- A policy that turns a tool off blocks the plan.

Running, checking the health of the deploys, the audit entries (as
`ai:<person>`) and undo all work as in ADR-039. Agents' plans do not expire
each other, unlike the plans that follow a diagnosis. An agent may have
several changes waiting.

`deploy_image` is new, and offered to agents only, not to the diagnosis
model. It swaps the image of a service that runs one. Its undo rolls back
to the deploy before it. Services built from git deploy by pushing, and
databases and Compose services keep the image Slipway or the stack gives
them.

The tool's answer says where the plan stands. When it waits, the answer
tells the agent to ask the user to approve it on the dashboard's Approvals
page or with `slip ai approve`, and not to approve it itself. `get_plan`
lets the agent check back later.

**An agent cannot approve its own plan.** The plan records the API token
that proposed it, and an approval sent with that same token is refused with
403. A person approves from the dashboard, or from their own `slip login`.

The other changes act directly, within the member's role:
- `diagnose` only reads, and its plan goes through the policies.
- `deploy_template` adds new services. A community template needs
  `accept_untested`, which the tool tells the agent to set only after
  asking the user.
- `backup_now` adds a backup.

**Scoped tokens.** An API token can now be narrower than its owner:
- **Read-only:** the request acts as at most a Viewer.
- **Projects:** the request reaches only those projects, as at most a
  Developer, so it can never manage members or reveal secrets.
- **Expiry:** after it, the token stops working.

The scope narrows the user when the token is authenticated, so every
existing check applies unchanged. A scoped token cannot widen itself:
- tokens it creates inherit its scope and expiry;
- it can revoke only itself.

The scope is set with `slip tokens create --read-only --project P
--expires 30d`, or in Settings → API tokens.

## Consequences

- Any MCP client can use Slipway with no extra service: Claude Code,
  Cursor, Claude Desktop, VS Code, or the Agent SDK.
- Production changes from agents wait for a person by default. Teams that
  trust an agent can widen this with a policy, and narrow it with a scoped
  token.
- Tools that call the API cost a loopback round trip on `/mcp`. In return,
  the tools can never do more than the API allows.
- Stateless sessions mean no server-to-client requests (sampling,
  elicitation). None of the tools needs them.
- OAuth sign-in for remote connectors (claude.ai "Add custom connector")
  needs an authorization server in slipd. It is a later step; until then,
  remote clients send a bearer token.

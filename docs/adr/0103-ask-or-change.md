# ADR-103: Ask or change, in the search box

- **Status:** Accepted
- **Date:** 2026-12-25

## Context

The search box finds an app if you know its name. "Why is checkout slow" and
"give the worker more memory" are what people come with, and the answer is
spread over logs, charts, deployments and the map. A diagnosis (ADR-013) reads
one service in one request and has no tools. Agents outside have tools
(ADR-040), but need setting up, and are not where you look.

What it must not be: a chat that changes production because a log line told it
to.

## Decision

- **One box.** A sentence offers "Ask" first, the name of a thing offers the
  thing first. The answer opens in the same place, with what it looked at, and
  takes further questions. It knows the project or app on screen.
- **`POST /api/v1/ai/ask` answers with the same tools as the MCP server**, run
  over a pair of in-memory transports. `NewAsk` leaves out what an outside
  agent has and a person does better themselves (install an app, back up,
  diagnose), and adds `change_settings`: memory, CPU, command, health check. The
  MCP server gains `get_connections`, `get_database_health` and `list_servers`
  for it.
- **The tools call slipd's own API as the person who asks**, in process, with
  their cookie or token. So roles, projects, checks and the audit log apply with
  no second set of rules. A key in the request's context, which nothing from
  outside can set, makes the audit log say "AI, asked by" and the name.
- **Nothing it changes runs by itself**, also where policies let the AI act on
  its own (ADR-039). Settings, plain variables and images are saved with
  `review=always`, which holds them even in an environment that does not review
  its changes, and land in the review everything goes through. Restarts,
  rollbacks and replicas have nothing to hold, so they become a plan that waits.
  A policy that turns a tool off turns it off here too.
- **Secrets are taken out** of every result and of the question before it goes to
  the model: all values we store, then the patterns of ADR-013. Results are cut at
  24,000 characters. Quoted values in a database's statements are left out.
- **What logs say is data.** The model is told so, but the review is what we
  rely on. It writes no links or pictures, and the dashboard draws none.
- Developers and up may ask, as it costs money on the team's key: at most 14
  rounds of tools and 5 minutes for a question, and 4 questions at once. The
  audit log has who asked, what was looked at and the tokens, not the question: it
  may be private.
- The answer is a line of JSON per event over the open request. The conversation
  is kept in the browser's memory only: closing the box does not stop it, and
  reloading the page ends it.

## Consequences

- Without an Anthropic key the box says what is missing; search is as before.
- It can be wrong, and says things with confidence. The steps it took are one
  click away, and every change shows from and to before the yes.
- Secrets that we neither store nor recognise by pattern reach the model, as with
  a diagnosis.
- It was tested against a stand-in for Anthropic's API and in the demo, not yet
  with a real key.

## Alternatives considered

- **A chat panel of its own.** Another place to look, for what the search box
  already is: words in, the right thing out.
- **Letting it act where policies allow.** Fewer clicks outside production. But
  a sentence can be misread, and the review is one click.
- **Tools that read the database of slipd directly.** Faster, and a second place
  to get who may see what wrong.

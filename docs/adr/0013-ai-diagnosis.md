# ADR-013: Read-only AI diagnosis

- **Status:** Accepted
- **Date:** 2026-12-09

## Context

When a deploy or build fails, the user has to put together what changed, what
the build printed and what the container wrote before it died, then work out
the fix. The last item of the MVP roadmap was an AI that does this reading for
them. It must not be able to break anything, and it must not leak secrets to a
model provider. The user chose:

- Fetch a service's recent container output from its node when asked, which
  also gives the Control Center a Logs tab. Slipway does not store logs yet.
- Claude first, behind a provider interface so others can follow. Each
  installation brings its own API key, set in Settings.
- Diagnose only when asked: a **Diagnose** button on a failed deploy and on the
  health strip of a failing service, and `slip diagnose`. Nothing runs on its own.

## Decision

### The AI only reads

A diagnosis is one request to the model: Slipway gathers the evidence, sends
it, and stores the answer. The model gets no tools, so it cannot run commands,
call Slipway's API or change a service. Its answer suggests `slip` commands for
the user to run. Diagnoses are kept per service (`diagnoses` table) with who
asked, the model, the token counts and the exact text that was sent, so anyone
can check what left the server (**What was sent** in the dashboard,
`slip diagnose --show N --prompt`).

### What it reads

The subject is a deploy, a build or the service as it is. With none given,
Slipway picks the newest failed deploy (skipping automatic rollbacks) unless a
later one succeeded, else a failed latest build, else the service. The prompt
has:

- the service: image or git source, database engine, domains, its node and
  whether it is connected, the node's last report on the workload, the names
  (never the values) of its secrets, and its spec;
- the last 10 deploys;
- for a deploy, its spec and what changed since the last deploy that
  succeeded, as `+`, `-` and `~` lines;
- for a build, its commit, status and log;
- the last 300 lines of the container's output, and the output of the failed
  deploy's container.

Each section is cut to 40,000 characters, keeping the end, where errors are.

### Logs come from the node, on demand

Agents only pushed reports to slipd. Now each agent also opens a
`WatchRequests` stream; slipd sends a request with a random id and the agent
answers with `Reply`. slipd checks the reply comes from the node it asked, and
gives up after 20 seconds. The first request is `logs`: the agent reads the
serving container's output from Docker (at most 1,000 lines and 1 MiB) for a
workload the node runs. A failed rollout removes its new container, which used
to lose the very output that says why. The agent now keeps the last 300 lines
of a failed container before removing it and returns them with the logs. Older
agents answer `Unimplemented` and are left alone. The Control Center's **Logs**
tab and `slip logs` use the same request.

### Secrets are taken out before anything is sent

Before the prompt leaves slipd, every secret value in the service's
environment, and the API key itself, becomes `[secret]`. Patterns then mask
what the user may not have marked secret: passwords in URLs, Anthropic, OpenAI,
GitHub, AWS and Slack keys, JWTs, bearer and basic credentials, private keys,
and `key=value` pairs whose key names a password, secret, token or key.
Redaction can still miss a secret that looks like neither, which is why the
sent text is kept and shown.

### Claude, behind a provider interface

`internal/ai.Provider` has `Check` (verify a key without spending tokens: it
reads the model's metadata) and `Complete`. The Anthropic provider uses the
official Go SDK with `claude-opus-5-5` by default, high effort and
server-side fallbacks. Settings also offers Sonnet 5.5 and Haiku
5.5 for lower cost. A refusal, a cut-off answer and API errors become plain
messages ("Anthropic refused the API key", "does not know this model"). The
SDK honors `ANTHROPIC_BASE_URL` in slipd's environment, which lets a proxy or
gateway sit in front of the API.

Diagnoses run in the background and report through the event stream, so the
dashboard updates when one finishes. At most 2 run per service at once, and
one still running after 5 minutes is marked failed.

## Consequences

- Each installation pays for its own usage. A diagnosis is typically tens of
  thousands of input tokens at most, because each section is capped.
- The API key is stored in Postgres like the other secrets, unencrypted at
  rest for now. It is never returned by the API.
- Evidence leaves the server. Redaction covers the known shapes and secrets,
  and the sent text is visible, but users with strict rules should not turn
  this on.
- The request channel is general: later node requests (a shell, file reads)
  can use it.
- Not yet tested against the real Anthropic API: the tests and local checks
  use a stand-in API that answers like it.

## Alternatives considered

- **Diagnose every failure automatically.** It would spend the user's tokens
  without asking. Kept for later as an option.
- **An agent with tools that can act** (roll back, change variables). More
  useful, but a model that can change production needs approvals and limits
  first. Read-only came first.
- **Store all logs centrally.** Useful on its own, but it is a log pipeline;
  the on-demand request covers diagnosis now.
- **A local model.** Not good enough at this yet for most users' hardware; the
  provider interface leaves room for one.

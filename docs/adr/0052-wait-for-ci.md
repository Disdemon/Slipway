# ADR-052: Deploy a pushed commit only once its CI passed

- **Status:** Accepted
- **Date:** 2026-12-13

## Context

A push built and deployed at once (ADR-007), whatever the repository's own CI
said about the commit a few minutes later. A health check catches a service
that does not start, not one that starts and is wrong. The user chose:

- Waiting for CI is opt-in per service, set in the dashboard, `slipway.toml`,
  the API and the CLI.
- Every status and check the git host reports on the commit must succeed.
  Slipway's own status does not count.
- Webhooks say when to look, with polling as a fallback. A limit per service,
  1 hour by default.
- A failure or a timeout deploys nothing, and is not a failed deploy. A newer
  push replaces one still waiting.
- Manual deploys, rollbacks and redeploys do not wait. Previews do what their
  base service does.

## Decision

### A commit is held before it is built

A pushed or preview build of a gated service is queued in a new status,
`waiting`, with no builder. It is given one only when the checks pass, so CI and
Slipway do not build the same commit side by side on a server that also serves
traffic, and a commit that fails costs nothing. The price is that the build
starts after CI, not alongside it.

`ci_failed` ends a wait without a build. It is not `failed`: nothing was built
or deployed, no deploy alert fires, and the service's state is that of what it
runs. The service page, the deploy list and the Activity tab show both, with a
link to the check that holds or failed the commit.

A newer push supersedes an older one that waits. Builds that already passed and
are queued or running go on until the newer one passes too.

### What counts

What the host reports is read from its API:

| Host | Read | Passes |
| --- | --- | --- |
| GitHub | commit statuses, check runs (latest), check suites | success, neutral, skipped |
| GitLab | commit statuses (jobs and external) | success, skipped, an optional manual job |
| Gitea, Forgejo | the combined commit status | success, skipped |
| Bitbucket | commit build statuses | successful |

- On GitHub an unfinished check suite counts as pending if it has runs or is
  GitHub Actions': every app that may write checks gets a suite, and most never
  use it.
- On GitLab, pipelines are read only when there are no job statuses, or to find
  one whose configuration was wrong. A pipeline's own status can include the
  statuses Slipway sets.
- "Every check" is taken literally: a job with `allow_failure` that failed
  blocks the deploy.
- Statuses named `slipway/...` are left out, whichever Slipway set them.

A commit goes on once every check has succeeded and none has been added for 30
seconds, since one workflow can finish before another registers. Any failure
ends the wait at once: a re-run that later passes is deployed by hand or with
the next push.

### What cannot be told is not deployed

Watch paths (ADR-050) build when in doubt. A gate does the opposite. If the
checks cannot be read (no token, a GitHub App without the permission, a host
that is down), the build waits and says why, and ends `ci_failed` at the limit.
A commit with no checks at all ends after 10 minutes, or the limit if shorter:
nothing is going to report. Watch paths and skip markers are applied first, so
a `[skip ci]` commit is skipped outright and never waits.

### Webhooks and polling

GitHub's `status`, `check_run` and `check_suite`, GitLab's pipeline events,
Gitea's `status` and Bitbucket's commit status events mark the matching builds
due. The delivery's content decides nothing. Without a delivery a commit is
asked about every 30 seconds, after 10 minutes every 2 minutes, and every 5
minutes without a token, as GitHub answers only 60 anonymous requests an hour.

Turning the gate on adds the events to a connection's webhook. The GitHub App
manifest now asks to read checks and subscribes to the check events. An app
made before needs **Checks: read** and those events added on GitHub.

### What is gated

Only commits that arrive by push or pull request. `slip deploy`, the build
button, redeploys, rollbacks and uploads are someone's decision and do not wait.
A rebuild a variable change starts (ADR-049) builds the running commit, never
the held one, and the held one stays waiting as the newest build. A service a
pushed `slipway.toml` or Compose stack creates or changes is gated like a push.

The setting is part of the service's git source (`wait_for_ci`,
`ci_timeout_seconds`, 1 minute to 24 hours). A deploy or file that does not
mention it keeps it. Turning it off lets a waiting build go.

## Consequences

- A repository whose CI runs only on pull requests, or only for some paths, has
  commits on its branch with no checks. Those are not deployed. The setting is
  for CI that runs on every push to the branch.
- Only the builds wait. A pushed `slipway.toml` or Compose file applies its
  other changes (variables, domains, a new image) at once.
- A rollback does not cancel builds under way (as before), so a commit that
  waited can still deploy after one.
- Anyone who can set a status on a commit can hold or release it. That is who
  the git host already trusts with its own branch rules. Names and links from
  the host are stripped of control characters and of links that are not http.
- Self-hosted GitLab and Gitea need a connection to be read.

## Alternatives considered

- **Build first, hold the deploy.** Faster to release, but it uses the builder
  for commits that never ship and competes with CI on small servers.
- **Trusting the webhook's verdict.** A delivery says one check finished, not
  that all did, and it may never arrive.
- **Choosing which checks are required.** A second list to keep in step with
  the repository. It can be added later.
- **Deploying a commit with no checks.** A gate that opens when CI did not run
  is not a gate.

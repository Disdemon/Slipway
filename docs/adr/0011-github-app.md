# ADR-011: Connecting GitHub through a GitHub App

- **Status:** Accepted
- **Date:** 2026-12-09

## Context

ADR-007 connected git repositories with a webhook per repository, pasted by
hand, and an optional GitHub token per service for private repositories and
commit statuses. ADR-009 added pull request previews over the same webhook and
refused every pull request from a fork, because Slipway could not tell whether
its author was trusted.

The tools Slipway is compared with connect GitHub once, through a GitHub App:
repositories are picked from a list, events arrive on their own, and access is
scoped to what the app was granted. The user's plan (step 2 of four) asked for
a one-time connection, a repository picker, write-access checks for forks, and
GitHub Deployments, with plain webhooks kept for other git hosts.

## Decision

### One app per Slipway, made from a manifest

Slipway has at most one GitHub App. It is not a shared app run by anyone else:
each Slipway makes its own through GitHub's **manifest flow**, so it belongs to
the operator's account or organization and its keys never leave their server.

1. In the Control Center's Settings, the operator chooses their account or an
   organization and presses **Create GitHub App**.
2. slipd makes the manifest: a name (`Slipway <public host>`, which GitHub's
   page lets them change), the webhook URL `<public URL>/hooks/github-app`, and
   the dashboard's `/settings/github` as the address to come back to. The
   browser posts it to GitHub, with a random **state** that slipd keeps for an
   hour.
3. GitHub sends the browser back with a code. slipd checks the state, once,
   and trades the code for the app's ID, private key, client secret and webhook
   secret, which it stores in Postgres.
4. The browser goes straight on to installing the app. GitHub sends it back
   with an installation ID, which slipd checks with GitHub, signed as the app,
   before recording it. Installation events keep the list current: installed,
   uninstalled, suspended, unsuspended.

The app asks only for what Slipway uses: contents and metadata read, commit
statuses, deployments and pull requests write; push and pull request events.

The app needs `--public-url`: without it GitHub could not deliver events, so
Settings says so instead of offering the button. The dashboard's
Content-Security-Policy lets forms post to `https://github.com` for step 2 and
nowhere else.

**Disconnect** forgets the app and its installations. The app stays on GitHub,
and the dashboard links to it so the operator can delete it there.

### Tokens

slipd signs a JWT as the app (RS256, nine minutes) and trades it for an
**installation token**, valid for an hour, which it reuses until five minutes
before it expires. An installation is found by the repository's owner: one
installation per account.

Wherever ADR-007 used a service's token, slipd now uses, in order:

1. the service's own token, if it has one, as before;
2. otherwise the installation token of the repository's owner, if the app is
   installed there;
3. otherwise none, which still works for public repositories.

That covers resolving branches, the token a builder fetches for a build
(`GetBuildSecrets`, still never in the cached desired state), commit statuses
and preview comments. A build is marked as needing a token when the app covers
its repository, so private repositories build with no setup.

### Events

The app's webhook, `/hooks/github-app`, is served on `--hooks-addr` too, and
checked with the app's webhook secret. Unlike a repository webhook it is not
tied to a service:

- A **push** builds every service, in any project and outside previews, that
  builds the pushed branch of the repository (matched without regard to case).
- A **pull request** is handled once per project that builds its base branch,
  exactly as ADR-009 describes.

A repository can have both a webhook and the app, so the same push may arrive
twice. A push of a commit whose build is already queued or running for the
service does not queue another.

### Forks

A pull request from a fork gets a preview only when the GitHub App says its
author has **write**, maintain or admin permission on the base repository.
Without the app, forks are refused as before. The preview builds the pull
request's head commit from the base repository, which serves it.

### Deployments

Through the app, every build is also a **GitHub deployment** of its commit to
the environment `<project>/<service>` (with the environment in between outside
production, so `shop/pr-12/web` for a preview). It is marked production in
production and transient in previews. Its status follows the build and deploy:
in progress while building and deploying, success with the service's first
domain as its URL, failure if the build or deploy failed, inactive if the build
succeeded but did not deploy. A successful deploy marks the environment's
earlier deployments inactive. Pull requests show a "View deployment" link.

Deployments use only the app's token, not a service's own: a personal token
may not have the permission, and failures would be noise.

## Consequences

- Connecting GitHub takes two confirmations on GitHub and no copying. A
  repository webhook and token still work for GitHub. Other git hosts connect
  with a token per host since ADR-035.
- Previews from forks work for collaborators, which open-source projects need.
- The app's private key and secrets are stored in Postgres as they are, like
  the tokens of ADR-007, until secrets encryption arrives.
- Only github.com is supported. GitHub Enterprise Server would need its own
  web and API addresses throughout; slipd reads `SLIPD_GITHUB_API_URL` and
  `SLIPD_GITHUB_WEB_URL` only so the flow can be tried against a stand-in.
- A build replaced by a newer one leaves its deployment in progress on GitHub
  until a later deploy of the same environment succeeds.
- The repository picker asks GitHub each time it opens; at most 1000
  repositories per installation are listed.

## Alternatives considered

- **A shared Slipway app.** One app run by the project would be one click to
  install, but every installation's events and tokens would go through a
  service the operator does not run, which goes against self-hosting.
- **Asking for a personal token once.** Simpler, but a personal token reaches
  everything its owner can, does not expire on its own, cannot be scoped to
  repositories, and gives no events: webhooks would still be pasted by hand.
- **OAuth for the dashboard's sign-in.** Signing in with GitHub is separate
  from building repositories and can come later; the app's client ID and
  secret are stored so it can.
- **Refusing forks until a label is added.** Workable, but it puts a manual
  step on every outside contribution; the permission check matches what
  Dokploy and Coolify do.

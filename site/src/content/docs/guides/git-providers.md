---
title: Git providers
description: Connect GitHub, GitLab, Gitea, Forgejo or Bitbucket so private repositories build and pushes deploy.
sidebar: { order: 2 }
---

Connecting a git host replaces a webhook and a token per service. Once connected:
- the repositories it reaches appear when you create a service;
- private repositories build;
- Slipway adds its webhook to each repository it builds, so pushes arrive without setup;
- each commit shows its build and deploy status.

Webhooks need the dashboard's public address. Run slipd with `--public-url` (the installer sets it).

## GitHub

GitHub connects through a GitHub App that belongs to you.

1. Open the Control Center's **Settings** and choose your account or an organization.
2. Press **Create GitHub App**. GitHub shows its own page to confirm the name.
3. Install the app on the repositories you want.

```sh
slip github          # the app and its installations
slip github repos    # the repositories it reaches
```

Each Slipway makes its own app, so its keys stay on your server. The app asks only for read access to contents, metadata and checks, and write access to commit statuses, deployments and pull requests. Tick **Let Slipway open pull requests** if you want [fixes the AI writes](/guides/ai/#fixes-of-your-code) to open as pull requests: the app then also asks for write access to contents.

With the app:
- pushes and pull requests arrive without a webhook per repository;
- each commit and pull request shows its build, and a GitHub deployment links to the service;
- pull requests from forks get a [preview](/guides/previews/) only when their author has write access.

## GitLab, Gitea, Forgejo and Bitbucket

These connect with an access token, once per host: **Settings → Git**, or:

```sh
echo "$TOKEN" | slip git connect gitlab --token-stdin                                  # gitlab.com
echo "$TOKEN" | slip git connect gitlab --url https://git.example.com --token-stdin    # self-hosted
echo "$TOKEN" | slip git connect gitea --url https://gitea.example.com --token-stdin   # also Forgejo
echo "$TOKEN" | slip git connect bitbucket --workspace acme --token-stdin
slip git                          # list connections
slip git repos HOST               # repositories a connection reaches
slip git disconnect HOST          # forget it and remove its webhooks
```

`HOST` is a connection's ID or address. The token needs:
- **GitLab:** a personal, group or project access token with the `api` scope, at Maintainer level so Slipway can add webhooks.
- **Gitea and Forgejo:** an access token with `write:repository` and `write:issue`, from a user who administers the repositories.
- **Bitbucket Cloud:** a workspace access token with repository, pull request and webhook scopes. Add admin scopes to check fork authors.

Slipway checks the token before it saves it. Bitbucket Data Center is not supported.

With a connection, Slipway clones private repositories, adds its webhook to each repository a service builds, marks commits as `slipway/<service>`, and comments preview links on merge and pull requests. A request from a fork gets a preview only when its author can write to the target repository.

## Commit statuses

With a connection, the GitHub App, or a service's own token, Slipway marks each commit with its build and deploy: pending while building, then success or failure. Each links to the service in the dashboard. Without a connection, statuses work for gitlab.com and bitbucket.org with a service's own token. A self-hosted GitLab or Gitea needs a connection.

A push that a service is not built for because of its [watch paths](/guides/deploying/#watch-paths) is marked successful with `Skipped:` and the reason, so a branch rule that requires the status does not wait for it. A [skip marker](/guides/deploying/#skip-a-deploy-from-the-commit-message) puts no status on the commit: it must not turn a required check green for code that was never built.

## Waiting for CI

A service that [waits for CI](/guides/deploying/#wait-for-ci) reads the checks of each pushed commit.

- **GitHub App:** an app made before this feature lacks the permission. On GitHub, open the app's settings, give it **Checks: read**, subscribe to the **Status**, **Check run** and **Check suite** events, and accept the new permission on the installation.
- **Connections:** turning the setting on adds the pipeline or status events to the webhook Slipway made.
- **Hand-made webhooks:** add the events yourself (GitHub: Statuses, Check runs, Check suites; GitLab: Pipeline events; Gitea and Forgejo: Status; Bitbucket: build status created and updated). Without them Slipway still asks the host, only less often.
- **No token:** a public repository on github.com can be read without one, every 5 minutes. A self-hosted GitLab or Gitea needs a connection.

While a commit waits, its `slipway/<service>` status is pending, and it becomes a failure if the commit is not deployed.

## Hand-made webhooks

You can skip the connection and paste a webhook by hand, in any host's format:

```sh
slip webhook site
```

It prints the URL, the secret and the fields to set for each host. You then give the service its own token (`--git-token-stdin`) for private repositories. See [Deploying services](/guides/deploying/).

## Learn more

- [ADR-011: GitHub App](/adr/0011-github-app/)
- [ADR-035: Git hosts](/adr/0035-git-hosts/)
- [ADR-007: Builds from git](/adr/0007-builds-from-git/)

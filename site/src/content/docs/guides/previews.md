---
title: Previews
description: Give a pull request, a branch or an image its own temporary environment, served at its own address.
sidebar: { order: 6 }
---

A preview is a temporary copy of your project at an address of its own, to try a change or show it to somebody without touching what is live. There are two ways to get one:

- **By itself, for each pull request.** Open a pull request into the branch an app is built from, and Slipway makes the preview and posts its link there.
- **By asking for it**, for [any other branch, or for an image](#preview-a-branch-or-an-image).

Each is an environment of the project, copied from `production` unless you choose another, and is removed after 3 days without an update unless you change that.

Previews are off until you turn them on for a project. Those of pull requests need a git service, and a webhook or a [connected git host](/guides/git-providers/) that sends pull request events.

## Turn them on

Open the project's **Settings**, and choose **Turn on** next to Previews. You can change the settings there later, or turn previews off again. Or use `slip`:

```sh
slip previews enable --project shop --domain preview.example.com
slip previews enable --project shop --domain preview.example.com --base staging --ttl 48h --max 3
```

- `--domain` is the base of preview addresses. Point a wildcard DNS record, `*.preview.example.com`, at your servers. With a Cloudflare token Slipway does it for you. See [Domains and HTTPS](/guides/domains-and-https/). With one server you need no domain: the dashboard offers a free address.
- `--base` is the environment previews copy (default `production`).
- `--ttl` is how long a preview lives after its last update (default 72h).
- `--max` caps how many previews a project has at once (default 5).

```sh
slip previews                         # list previews of all projects
slip previews --project shop
slip previews rm --project shop pr-12
slip previews disable --project shop  # remove them all and turn previews off
```

## Preview a branch or an image

Open the menu of environments at the top of the project and choose **New preview of a branch or image**. Pick the app, then:

- **A branch** of its repository. Every app built from that repository is built from the branch. The preview follows it: each push updates it, and deleting the branch removes it. For that the app needs its webhook or a connected git host, as for deploying on push.
- **Another image**, such as `ghcr.io/acme/web:2.0-rc1`. It runs in the app's place, with the app's variables, ports and health check. A new version under the same tag is not noticed by itself.

Databases start empty, and secrets are never copied. If an app needs one to start, choose **Set test values** after creating the preview.

**Update now** on the preview gets the newest commit or image, and starts its time over. With `slip`, run the same command again:

```sh
slip previews create --project shop --branch feature/gift-cards web
slip previews create --project shop --image ghcr.io/acme/web:2.0-rc1 web
```

The environment is named after the branch or the image, here `gift-cards` and `web-2-0-rc1`. Each app with a domain gets `<service>-<project>-<environment>.<domain>`, here `web-shop-gift-cards.preview.example.com`. The preview shows it at the top, to open or copy.

It is removed after 3 days without an update, or however long you set. You need the developer role.

## What a preview contains

- A service built from the pull request's or the branch's repository builds the newest commit there, unless a pull request changes none of its [watch paths](/guides/deploying/#watch-paths). It then runs the base's current image, if it can: see below.
- Every other service runs the base's current image.
- A service with a domain gets one preview address, `<service>-<project>-pr-<N>.<domain>` for a pull request.
- Host ports are dropped.
- Volumes start empty and are removed with the preview, so a database service gets an empty database in each preview.
- The preview updates on each push, and is removed when the pull request closes or its time runs out.
- With a token or a connected host, Slipway keeps one comment on the pull request with the preview's links, and commit statuses show each build.

## Let idle previews sleep

Most previews are opened a few times and then forgotten, but use memory until they are removed. **Put to sleep when nobody visits** in the settings of previews stops them after that long without a visitor, and the next visitor [wakes them](/guides/servers-and-scaling/#sleep-when-nobody-visits):

```sh
slip previews enable --project shop --sleep-after 15m
```

Without it, each app in a preview uses the same sleep time as the app it copies. A change applies to a preview from its next push. Databases of previews stay awake.

## Waiting for CI

A preview of a service that [waits for CI](/guides/deploying/#wait-for-ci) builds a pull request's commit only once its checks pass.

## Watch paths and skip markers

With [watch paths](/guides/deploying/#watch-paths), a preview builds only what the pull request touches:

- A later push builds a service again only if the commits since its last build touch its paths, or what its builds get has changed.
- A service whose [build variables](/guides/environments-and-variables/#build-variables-and-build-secrets) have other values in the preview, such as the address of the preview's API, is built even if the request does not touch it: the base's image holds the base's values. A build secret the preview does not have makes no difference.
- A pull request that touches none of them, where the preview would only copy the base, gets no preview.
- A head commit with a [skip marker](/guides/deploying/#skip-a-deploy-from-the-commit-message) leaves the preview as it was, and does not extend its time.

## Variables and overrides

A preview gets the base's variables, with references resolved to the preview's own services. It never gets the base's secrets. Keep production passwords and keys as secrets (`slip env set --secret`) and previews cannot reach them. A reference to a secret that was not copied becomes empty, and the pull request comment says which.

A plain variable that is not a reference, such as an external `DATABASE_URL`, still points where the base's does. Override variables for every preview:

```sh
slip previews env --project shop
slip previews env set --project shop STRIPE_KEY=sk_test_...
slip previews env unset --project shop STRIPE_KEY
```

Previews also get `SLIPWAY_PREVIEW=true` and, for a pull request, `SLIPWAY_PREVIEW_PR`, its number.

A preview's builds get the variables the base marks [for the build](/guides/environments-and-variables/#build-variables-and-build-secrets), with the preview's own values. A build secret is a secret, so a preview does not have it unless you set it there.

## Which pull requests

A pull request is previewed when its base branch is the branch the service builds, and its head is in the same repository.

:::caution
A pull request from a fork runs code from someone outside the repository. It gets a preview only with the GitHub App, and only when its author has write, maintain or admin permission. Other connected hosts check write access too. Without that, forks are never previewed.
:::

## Learn more

- [ADR-009: Preview environments](/adr/0009-preview-environments/)
- [ADR-010: Environments and variables](/adr/0010-environments-and-variables/)
- [ADR-011: GitHub App](/adr/0011-github-app/)
- [ADR-105: Previews of a branch or an image](/adr/0105-branch-and-image-previews/)

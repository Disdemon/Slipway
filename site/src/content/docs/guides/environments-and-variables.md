---
title: Environments and variables
description: Organise services into projects and environments, and set variables, secrets and references between services.
sidebar: { order: 5 }
---

## Projects and environments

Services live in **projects**. A project's services run in **environments**. Every project has `production`, which you cannot remove. Make others, such as `staging`.

```sh
slip projects                         # projects and their environments
slip projects create shop
slip projects rm shop                 # an empty project
slip projects rm --services 3 shop    # and the 3 services it has, if it has exactly 3
slip environments --project shop
slip environments create --project shop staging                       # empty
slip environments create --project shop --from production staging    # a copy of production
slip environments rm --project shop staging
```

A copy with `--from` takes each service's spec, source and variables. It does not take secrets, domains or host ports. Its volumes start empty, and services built from git build again. Services in an environment reach each other by name, and each environment's volumes are its own.

Commands work in the `default` project and its `production` environment unless you pass `--project` and `--environment`:

```sh
slip ps --project shop
slip env set --project shop --environment staging --secret db PASSWORD
```

In the dashboard, pick an environment, or make one, under its name at the top of the project.

### Copy changes to another environment

Try something in `staging`, then take it to `production` without typing it again. Open the menu with the environment's name and choose **Copy changes to another environment**. It lists what differs, service by service, with what `production` says now and what it would say. Pick what you want.

- **Nothing is picked for you.** Environments differ on purpose, in their addresses for example.
- **Changes wait for [your review](/guides/deploying/#review-changes-before-they-deploy)** in the target, unless you turned reviewing off there.
- **A service that is new there** is copied whole and starts right away, with the shared variables it uses. A database starts empty, with its own passwords.
- **Values of secrets are never copied.** You see which ones the target lacks, and can type a value for each.
- **What only the target has** stays, unless you pick it to be removed. Services are never removed.
- **Names follow:** `db.staging.shop.internal` in a value becomes `db.shop.internal`.
- Domains, open ports, replicas, git branches and cron jobs are each environment's own, and are not compared.

```sh
slip changes compare --project shop --from staging                       # what production lacks
slip changes copy --project shop --from staging web/variable:LOG_LEVEL   # one change, deployed at once
slip changes copy --project shop --from staging --wait web worker        # all that is new in web, and worker; waits for review
```

## Variables

```sh
slip env web                               # variables and secrets of a service
slip env set web LOG_LEVEL=debug           # set one, as a new deploy
slip env unset web LOG_LEVEL
```

You can also pass `-e KEY=VALUE` to `slip run`. Changing a variable is a health-gated deploy, so a bad value rolls back. See [Deploying services](/guides/deploying/).

### In the dashboard

A service's **Variables** tab shows them as a table. **Raw editor** shows the same as `KEY=VALUE` lines, to paste a whole `.env` file. A value with several lines, such as a private key, goes between double quotes there.

- What you typed stays while you look at another tab of the service, and when a deploy happens meanwhile. Leaving the service asks first.
- Saving sends only what you changed, so a variable a colleague added meanwhile stays. If you both changed the same one, the dashboard says so before you save.

## Secrets

A secret is a variable that Slipway never shows again.

```sh
slip env set --secret db POSTGRES_PASSWORD     # the value is read from stdin
```

- It is stored apart from the service's spec and encrypted.
- The API and the dashboard list its name, never its value.
- It is not part of deploy history. A rollback keeps today's secrets.
- Its value is **never copied** into another environment or a [preview](/guides/previews/). Set it in each.
- A name is either a variable or a secret, not both.

## Build variables and build secrets

Variables reach a service's containers. A service built from git or uploaded source can give them to its builds too, which a front end that inlines values while building needs, such as its API's address. Each variable has a scope:

| Scope | Containers | Builds |
|---|---|---|
| `runtime` (default) | yes | no |
| `build` | yes | yes |
| `build-only` | no | yes |

```sh
slip env set web --build NEXT_PUBLIC_API=https://api.example.com
slip env set web --secret --build-only NPM_TOKEN < token.txt
slip env scope web build LOG_LEVEL          # change one already set
slip run --name web --git https://github.com/you/web --build-var NEXT_PUBLIC_API=https://api.example.com
```

In the dashboard, pick the scope beside each variable. A build variable's name is letters, digits and underscores, and does not start with a digit.

In a Dockerfile, declare a plain variable with `ARG`, and mount a secret in the steps that need it:

```dockerfile
ARG NEXT_PUBLIC_API
RUN --mount=type=secret,id=NPM_TOKEN,env=NPM_TOKEN npm ci
RUN npm run build
```

Without `env=`, the secret is a file at `/run/secrets/NPM_TOKEN`. Railpack gives every build variable to its build steps as an environment variable, plain or secret.

**Secrets and plain values.** A secret, or a variable that refers to one, reaches a build as a BuildKit secret: Slipway keeps it out of the image's layers and history, and masks it in the build log. A plain build variable shows in the image's history, so use a secret for anything private. Whatever your build writes into the image stays there, secrets included, and a front end that inlines a value publishes it. The log masks a secret as written, not encoded or split.

**Changes rebuild.** Changing a value, name or scope that builds get builds the running commit again and deploys it, or the commit already being built. If the containers' variables change too, they deploy at once with the current image, then the new image follows. A commit that failed, was canceled or was rolled back from is not deployed this way. A rollback runs an earlier image, with the values it was built with, and after you roll a service back a change starts no build until another deploy is made (unless a build is already under way): Slipway says so, and you deploy the commit you want. Its own rollback of a failed deploy does not hold builds back.

Copies and previews keep the scopes. They get no secrets, so set those in each; until then the build log names what is missing.

A rebuilt image runs the [pre-deploy command](/guides/deploying/#pre-deploy-command) like any new version. A variable that builds and containers both get deploys twice, at once and after the build, so the command runs twice: keep it safe to repeat.

Builds with variables need the builder's agent to be as new as `slipd`. An older one fails the build rather than deploy an image built without them.

## References

A variable can refer to another service's variable in the same environment, as `${{service.VAR}}`:

```sh
slip run --name web --image you/web \
  -e 'DATABASE_URL=postgres://app:${{db.POSTGRES_PASSWORD}}@${{db.SLIPWAY_PRIVATE_HOST}}/app'
```

Copies of the environment then point at their own `db` without editing anything. A reference can refer to a secret, and a database's connection URL: `slip env set web 'DATABASE_URL=${{db.DATABASE_URL}}'`.

In the dashboard you do not need to know the syntax. On a service's **Variables** tab, **Connect** next to another service adds the variable that reaches it: a database's URL, or an app's private address and port. For anything else, type `${` in a value and pick from the list.

- References resolve when a deploy happens. The container gets the value. The stored spec keeps the reference.
- When a variable changes, the services that refer to it deploy again, each health-gated.
- Slipway refuses to save a reference to a service or variable that does not exist, or one that loops.
- A reference to a secret that is not set yet, such as in a copied environment, resolves to empty. The rest still deploys.

## Shared variables

When several services need the same value, such as an API key, set it once for the environment. In the dashboard, open the project's **Settings**, then **Shared variables**. On a service's **Variables** tab, **Use** adds one to it.

```sh
slip env set --project shop shared REGION=eu
slip env set --project shop --secret shared STRIPE_KEY < key.txt
slip env set --project shop web 'STRIPE_KEY=${{shared.STRIPE_KEY}}'
slip env --project shop shared                    # what is set
```

- A service gets a shared variable only when it refers to it, so a key for one service does not end up in all of them.
- Changing one deploys the services that refer to it, each health-gated. You cannot remove one that is in use.
- A shared variable can refer to a service's, such as `${{db.DATABASE_URL}}`.
- Each environment has its own. A copy of an environment, and a [preview](/guides/previews/), gets the plain ones and not the secrets.
- The secrets can come from [Infisical](/guides/secret-stores/), so that you keep them in one place.
- They are not in `slipway.toml`. Set them in each environment the file is applied to first.
- The name `shared` is taken, so a new service cannot have it. If an environment has one with that name already, it cannot have shared variables.

## Duplicate a service

**Duplicate**, in a service's **⋯** menu or a right click on the map, makes a new service in the same environment with the same settings, variables and secrets.

```sh
slip duplicate --project shop web web-next
```

It has none of the first one's data: volumes start empty, and a database is a new one with its own passwords. Domains, open ports and cron jobs stay with the first one, so that nothing answers or runs twice. It starts with one replica.

## Automatic variables

Every service gets these, and other services can refer to them:

| Variable | Value |
|---|---|
| `SLIPWAY_PROJECT`, `SLIPWAY_ENVIRONMENT`, `SLIPWAY_SERVICE` | its names |
| `SLIPWAY_PRIVATE_HOST` | the name other services reach it by: `db.shop.internal`, or `db.staging.shop.internal` outside production |
| `SLIPWAY_PUBLIC_URL` | `https://` and its first domain, when it has one |

## Learn more

- [ADR-010: Environments and variables](/adr/0010-environments-and-variables/)
- [ADR-016: Mesh](/adr/0016-mesh/)
- [ADR-063: Shared variables and duplicating a service](/adr/0063-shared-variables/)
- [ADR-049: Build variables and build secrets](/adr/0049-build-variables/)

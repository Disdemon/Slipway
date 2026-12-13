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
slip projects rm shop                 # only an empty project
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

In the Control Center each environment is a tab, with a button to make one.

## Variables

```sh
slip env web                               # variables and secrets of a service
slip env set web LOG_LEVEL=debug           # set one, as a new deploy
slip env unset web LOG_LEVEL
```

You can also pass `-e KEY=VALUE` to `slip run`. Changing a variable is a health-gated deploy, so a bad value rolls back. See [Deploying services](/guides/deploying/).

## Secrets

A secret is a variable that Slipway never shows again.

```sh
slip env set --secret db POSTGRES_PASSWORD     # the value is read from stdin
```

- It is stored apart from the service's spec and encrypted.
- The API and the dashboard list its name, never its value.
- It is not part of deploy history. A rollback keeps today's secrets.
- It is **never copied** into another environment or a [preview](/guides/previews/). Set it in each.
- A name is either a variable or a secret, not both.

## References

A variable can refer to another service's variable in the same environment, as `${{service.VAR}}`:

```sh
slip run --name web --image you/web \
  -e 'DATABASE_URL=postgres://app:${{db.POSTGRES_PASSWORD}}@${{db.SLIPWAY_PRIVATE_HOST}}/app'
```

Copies of the environment then point at their own `db` without editing anything. A reference can refer to a secret, and a database's connection URL: `slip env set web 'DATABASE_URL=${{db.DATABASE_URL}}'`.

- References resolve when a deploy happens. The container gets the value. The stored spec keeps the reference.
- When a variable changes, the services that refer to it deploy again, each health-gated.
- Slipway refuses to save a reference to a service or variable that does not exist, or one that loops.
- A reference to a secret that is not set yet, such as in a copied environment, resolves to empty. The rest still deploys.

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

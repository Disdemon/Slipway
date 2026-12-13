---
title: Your first deploy
description: Deploy an app from git with a domain and a database, then change it and roll it back.
sidebar: { order: 3 }
---
This walks through a small project, `shop`: a web app built from git, with a Postgres database. It assumes you have [installed Slipway](/start/install/) and signed the CLI in. Everything here can also be done from the dashboard's **Create** menu.

## 1. Make a project

```sh
slip projects create shop
```

A project holds services in environments. It starts with `production`.

## 2. Let a server build

Services from git are built on a server marked as a builder:

```sh
slip nodes                                          # find the server's id
slip nodes builder <node-id>
```

## 3. Add a database

```sh
slip db create --project shop --backup daily db
```

Slipway picks the image, the volume and the health check, and generates the passwords as secrets. Backups need somewhere to go; set your S3 bucket once with `slip backups storage set` (see [Backups and restores](/guides/backups-and-restores/)).

## 4. Deploy the app

```sh
slip run --project shop --name web --git https://github.com/you/shop \
  --domain shop.example.com -e 'DATABASE_URL=${{db.DATABASE_URL}}'
```

- Slipway builds the repository's Dockerfile, or detects the language with Railpack when there is none.
- `${{db.DATABASE_URL}}` refers to the database's own variable, so the app always gets the current one.
- The new container takes traffic once it passes its health check.
- Point `shop.example.com` at the server (`slip ps` shows which one runs it). The certificate comes on its own.

```sh
slip ps --project shop                              # where it runs and its status
slip builds --project shop web                      # build history; --log N for a build's log
```

## 5. Deploy on every push

Connect GitHub from **Settings → Create GitHub App**, or GitLab, Gitea, Forgejo or Bitbucket from **Settings → Git hosts**. Then every push to the branch builds and deploys, and pull requests can get [previews](/guides/previews/). Without either, `slip webhook --project shop web` prints a webhook to add to the repository.

## 6. Change it, and go back

```sh
slip env set --project shop web LOG_LEVEL=debug     # a new deploy, health-checked
slip deploys --project shop web                     # history
slip rollback --project shop web                    # back to the previous deploy that succeeded
```

## Next

- [Environments and variables](/guides/environments-and-variables/): a `staging` copy of production.
- [Logs, metrics and alerts](/guides/logs-metrics-alerts/): know when it breaks.
- [Compose and slipway.toml](/guides/compose-and-slipway-toml/): describe the project in a file.

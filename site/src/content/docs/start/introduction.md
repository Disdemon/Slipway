---
title: Introduction
description: What Slipway is, what it runs, and how it is put together.
sidebar: { order: 1 }
---
Slipway deploys apps, databases and preview environments to servers you own. You work from a dashboard (the Control Center), from the `slip` CLI, or by pushing to git, and Slipway builds, deploys and serves your app over HTTPS.

:::caution[Pre-alpha]
Slipway is not ready for production yet. Try it on a spare server, and [tell us what breaks](https://github.com/Disdemon/Slipway/issues).
:::

To look around before you install anything, open the [live demo](/demo/): the dashboard itself on made-up apps, in your browser.

## What it does

- **Deploys from git or an image.** A push builds your Dockerfile, or, with none, an image Railpack makes for Node, Python, Go, PHP, Ruby, Java, static sites and more. See [Deploying services](/guides/deploying/).
- **Rolls back on its own.** A new version takes traffic only once it passes its health check; if it fails, the previous one keeps serving.
- **Runs databases.** PostgreSQL, MySQL, MariaDB, MongoDB and Redis, with backups to your S3 bucket that are restored and checked every day. See [Databases](/guides/databases/).
- **Keeps files.** S3-compatible storage for uploads and pictures, which an app connects to in one click. See [File storage](/guides/file-storage/).
- **Copies environments.** Every project has `production`; make `staging` as a copy, and get a `pr-<N>` preview for each pull request. See [Previews](/guides/previews/).
- **Spans servers.** Servers join a WireGuard mesh, services reach each other by name, and replicas spread across servers. See [Servers and scaling](/guides/servers-and-scaling/).
- **Watches and explains.** Logs, metrics, alerts, uptime checks from outside, and an AI that explains a failure and proposes fixes you approve. See [AI](/guides/ai/).
- **Works for a team.** Roles, project limits, two-factor, single sign-on, passkeys and a hash-chained audit log. See [Teams and access](/guides/teams-and-access/).

## How it is built

- **slipd** is the control plane: the API, the dashboard, and its state in Postgres.
- **slip-agent** runs on every server. It dials out to slipd and keeps the server at the state slipd signed: containers, the Caddy edge proxy, the mesh. Apps keep running if slipd is down.
- **slip** is the CLI. It does everything the dashboard does.

There is no Kubernetes or Swarm underneath: the agent runs containers with Docker. See [Architecture](/reference/architecture/).

## Next

1. [Install Slipway](/start/install/) on a server.
2. [Deploy your first app](/start/first-deploy/).

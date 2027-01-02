---
title: Secrets from Infisical
description: Keep your passwords and keys in Infisical, and have DokForge fetch them and restart the apps that use one that changed.
sidebar: { order: 10 }
---

If your team keeps its secrets in [Infisical](https://infisical.com), connect it once. DokForge fetches them, and when you change one there, the services that use it get the new value. It works with Infisical's cloud and with a server of your own.

## Connect it

First, in Infisical:

1. Make a **machine identity**. Keep **Universal Auth** on, and note its **client ID**.
2. Give it a **client secret**, and copy it.
3. Add the identity to your project, with a role that can read secrets. **Viewer** can. It reads every environment of the project, so use a role of your own if it should see only one.

Then, in DokForge, an Admin opens the project's **Settings**, chooses the environment, and under **Shared variables** chooses **Connect Infisical**. DokForge reads the secrets before it saves anything, so you see right away if something is wrong.

```sh
echo $CLIENT_SECRET | dok secret-store connect --project shop \
  --project-id 5f1c9a52-... --from prod --path / --client-id b8f7a1d4-...
```

For Infisical's European cloud add `--address https://eu.infisical.com`, and for your own server its address.

Each environment is connected on its own. Connect `production` to `prod` and `staging` to `staging`, and each has its own values.

## Use a secret

The secrets are [shared variables](/guides/environments-and-variables/#shared-variables). On a service's **Variables** tab, **Use** adds one. Or refer to it yourself:

```sh
dok env set --project shop api 'PAYMENT_KEY=${{shared.PAYMENT_KEY}}'
```

A service gets only the secrets it refers to.

## When a secret changes

DokForge reads Infisical every five minutes, and right away with **Sync now** or `dok secret-store sync`. Services that use a secret that changed are deployed, and the old version runs until the new one answers. This does not wait for [review](/guides/deploying/#review-changes-before-they-deploy), since the change was made in Infisical.

| | |
|---|---|
| **Infisical cannot be reached** | Services keep the last values, and can restart and deploy. After 30 minutes the alert **Secrets out of date** (`secrets_stale`) fires. |
| **A secret is gone there, but a service uses it** | Its last value stays, and the page says so. |
| **DokForge has a value of its own by that name** | DokForge's is used. Choose **Use Infisical's value** to change over. |
| **A name cannot be a variable**, such as `web-key` | It is left out, and the page names it. |

Folders inside the one you chose are not read. Secrets the folder imports are.

## Disconnect

**⋯ → Disconnect** ends it. Nothing restarts: the secrets stay with their last values, and you change them in DokForge from then on.

## What DokForge can do there

It only reads. The client secret and the secrets are encrypted in DokForge's database, and neither is shown again. The [audit log](/guides/activity-and-audit/) has the names of what changed, never a value.

## Read more

- [ADR-108: Outside secret stores](/adr/0108-outside-secret-stores/)

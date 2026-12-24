---
title: Marketplace
description: Deploy a ready-made app and its databases in one step, from about 570 in the Marketplace.
sidebar: { order: 4 }
---

The Marketplace has about 570 ready-made apps. Each comes with its databases, passwords and certificate.

Open **Marketplace** in the dashboard, or press `G` then `K`. Search by name or by what an app is for, such as *photos* or *invoices*. An app's page shows what it runs, how its parts connect, which folders it keeps, and the file that sets it up.

To deploy it, choose a new project or one you have, give it a domain or take a free address, and press **Deploy**. **Create → Marketplace** in a project deploys into that project.

## From the command line

An app in the Marketplace is a *template*.

```sh
slip templates                       # list the templates
slip templates show ghost            # what it runs, and its inputs
slip templates deploy --project blog --domain blog.example.com ghost
slip templates deploy --domain n8n.example.com --set KEY=VALUE n8n
```

`--domain` is where the app answers. `--set` gives other inputs, which `slip templates show` lists. Add `--project`, `--environment` and `--name` to say where it goes.

Passwords and keys that Slipway generates are printed once, when the app is deployed. Keep them. The dashboard and the CLI show them only this once.

A template is deployed once per environment, because its services have fixed names. Put a second copy in another environment or project.

## Tested by Slipway

Twenty apps are marked **Tested**: Plausible, Umami, Ghost, WordPress, n8n, Uptime Kuma, Gitea, Vaultwarden, RustFS, Metabase, Grafana, Nextcloud, Directus, listmonk, NocoDB, Meilisearch, PocketBase, Excalidraw, Mattermost and Paperless-ngx.

Each is a `slipway.toml` kept in the repository's [templates folder](https://github.com/Disdemon/Slipway/tree/main/templates). CI deploys every one each week, and Renovate keeps their images current. Their databases are Slipway's own, so you can schedule backups of them.

```sh
slip templates --verified            # only these
```

## Community apps

About 670 more are marked **Community**. They are converted from open-source collections and kept in the repository's [catalogue folder](https://github.com/Disdemon/Slipway/tree/main/catalogue), which lists where each comes from.

Every week a test server starts each of them, and the Marketplace shows what happened:

| Mark | Meaning |
| --- | --- |
| **Tested** | One of the built-in templates. Slipway checks that the app itself works. |
| **Starts** | It started and its page answered. Nobody tried more than that. |
| **Did not start** | It failed on the test server. Its page says why. It may need a setting of yours, such as a key, or not work. |
| **Community** | Not tried since its files last changed. |

Before you deploy one, look at what it runs:

```sh
slip templates --community
slip templates show slipway/immich      # catalogue/template: images, volumes, ports
slip templates deploy --untested --domain photos.example.com slipway/immich
```

`--untested` is needed for every community app, also one that starts: it says that you looked at what it runs. The dashboard shows the same on the app's page.

After you deploy an app it is yours: Slipway does not change it when the Marketplace does. Change its image like any other app's to update it.

### Manage catalogues

Admins choose where templates come from, under **Settings → Templates**, or:

```sh
slip templates catalogues                                   # list them
slip templates catalogues add --title Acme --token TOKEN acme https://example.com/index.json
slip templates catalogues off slipway                       # turn one off
slip templates catalogues on slipway
slip templates catalogues refresh acme                      # fetch now
slip templates catalogues rm acme
```

- A catalogue is one `index.json` at an https address. Use `--token` for a private one.
- Slipway's own catalogue can be turned off, not removed.
- slipd fetches each enabled catalogue when it starts and every hour after that.
- A template that fails the same checks verified ones pass, such as pinned images, is listed as left out. The rest load.
- An index can say which of its templates start, with `"checks"`: the address of a file on the same server like [Slipway's own](https://github.com/Disdemon/Slipway/blob/catalogue-checks/checks.json).
- If a fetch fails, the last copy that loaded is kept and the error is shown.

## Learn more

- [ADR-021: Templates](/adr/0021-templates/)
- [ADR-038: Community templates](/adr/0038-community-templates/)
- [ADR-072: The marketplace](/adr/0072-marketplace/)
- [ADR-081: Trying the community apps](/adr/0081-catalogue-checks/)

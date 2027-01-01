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
dok templates                       # list the templates
dok templates show ghost            # what it runs, and its inputs
dok templates deploy --project blog --domain blog.example.com ghost
dok templates deploy --domain n8n.example.com --set KEY=VALUE n8n
```

`--domain` is where the app answers. `--set` gives other inputs, which `dok templates show` lists. Add `--project`, `--environment` and `--name` to say where it goes.

Passwords and keys that DokForge generates are printed once, when the app is deployed. Keep them. The dashboard and the CLI show them only this once.

A template is deployed once per environment, because its services have fixed names. Put a second copy in another environment or project.

## Tested by DokForge

Twenty apps are marked **Tested**: Plausible, Umami, Ghost, WordPress, n8n, Uptime Kuma, Gitea, Vaultwarden, RustFS, Metabase, Grafana, Nextcloud, Directus, listmonk, NocoDB, Meilisearch, PocketBase, Excalidraw, Mattermost and Paperless-ngx.

Each is a `dokforge.toml` kept in the repository's [templates folder](https://github.com/Disdemon/DokForge/tree/main/templates). CI deploys every one each week, and Renovate keeps their images current. Their databases are DokForge's own, so you can schedule backups of them.

```sh
dok templates --verified            # only these
```

## Community apps

About 670 more are marked **Community**. They are converted from open-source collections and kept in the repository's [catalogue folder](https://github.com/Disdemon/DokForge/tree/main/catalogue), which lists where each comes from.

Every week a test server starts each of them, and the Marketplace shows what happened:

| Mark | Meaning |
| --- | --- |
| **Tested** | One of the built-in templates. DokForge checks that the app itself works. |
| **Starts** | It started and its page answered. Nobody tried more than that. |
| **Did not start** | It failed on the test server. Its page says why. It may need a setting of yours, such as a key, or not work. |
| **Community** | Not tried since its files last changed. |

Before you deploy one, look at what it runs:

```sh
dok templates --community
dok templates show dokforge/immich      # catalogue/template: images, volumes, ports
dok templates deploy --untested --domain photos.example.com dokforge/immich
```

`--untested` is needed for every community app, also one that starts: it says that you looked at what it runs. The dashboard shows the same on the app's page.

## Update an app

When the Marketplace has a newer version of an app, an **Update** button appears next to its name in the corner of the project's map. It shows the old and the new version, if the app goes offline for a moment, and:

- every setting, variable and service that changes
- what you changed yourself, which stays as you have it
- what is left to you, such as moving a database to a newer version

Nothing changes until you press **Update**. The app may change its data when the new version starts, and going back to the old version does not undo that. If the data matters, take a backup first.

```sh
dok templates update --project blog ghost          # show what would change
dok templates update --project blog --yes ghost    # do it
```

The name is that of the app's stack: the template's own, unless you gave another with `--name`.

DokForge never updates an app by itself. Apps deployed with an older DokForge than the one that added updates are not marked. Neither is an app whose file you replaced with your own.

### Where new versions come from

- **Apps DokForge tests** come with DokForge. When one has a newer version, it is deployed on a test server, also with the latest release of DokForge. If it works there, your server has it within about an hour. It takes only what that test signed.
- **Community apps** are looked at every week. An app moves to a newer version if it starts with it. New major versions wait until a person has looked at them.
- An app that needs a newer DokForge than yours stays at the version you have until you upgrade.
- Without a network, you have the apps that came with your DokForge and the last community apps it fetched.

The test starts an app on an empty server. It cannot tell whether a new version reads your data, so take a backup before an update if the data matters.

## Save your own template

Save a project you have running, and deploy it again in one step, for another customer or a new project.

1. In the project, press **Create**, then **Save production as a template**. It is also in the project's **Settings**.
2. Give it a title. Look at what it does with each password and key: *Make a new one* or *Ask each time*.
3. Open **other variables** to have it ask for some of those too. The rest keep their values.
4. Press **Save template**. It is now first in the Marketplace, under **Your templates**.

- It asks for a domain in place of each one the project has, also where a variable contains it.
- The values of secrets are never saved. A variable that looks like a password or key is asked for, unless you choose otherwise.
- Volumes and databases start empty.
- Cron jobs, the server a service runs on and a database's public address are not part of it. The dialog lists what is left out.
- Everyone who signs in to your DokForge can see and deploy it, including the variables it keeps.

Update the template when the project has changed: **Update template** is on the template's page and in the project's **Settings**. What you deployed from the template is then offered an [update](#update-an-app).

```sh
dok templates save --project shop --title Shop                      # show what it would ask for and keep
dok templates save --project shop --title Shop --ask web.SHOP_NAME --yes
dok templates deploy --project new-shop --domain new.example.com --set stripe_key=KEY own/shop
dok templates rm own/shop
```

Developers can save a template. Admins can remove one.

### Manage catalogues

Admins choose where templates come from, under **Settings → Templates**, or:

```sh
dok templates catalogues                                   # list them
dok templates catalogues add --title Acme --token TOKEN acme https://example.com/index.json
dok templates catalogues off dokforge                       # turn one off
dok templates catalogues on dokforge
dok templates catalogues refresh acme                      # fetch now
dok templates catalogues rm acme
```

- A catalogue is one `index.json` at an https address. Use `--token` for a private one.
- DokForge's own two can be turned off, not removed. With **Apps DokForge tests** off, you have the versions that came with your DokForge.
- dokd fetches each enabled catalogue when it starts and every hour after that.
- A template that fails the same checks verified ones pass, such as pinned images, is listed as left out. The rest load.
- An index can say which of its templates start, with `"checks"`: the address of a file on the same server like [DokForge's own](https://github.com/Disdemon/DokForge/blob/catalogue-checks/checks.json).
- If a fetch fails, the last copy that loaded is kept and the error is shown.

## Learn more

- [ADR-021: Templates](/adr/0021-templates/)
- [ADR-123: New versions of templates between releases](/adr/0123-templates-between-releases/)
- [ADR-038: Community templates](/adr/0038-community-templates/)
- [ADR-072: The marketplace](/adr/0072-marketplace/)
- [ADR-084: Your own templates](/adr/0084-own-templates/)
- [ADR-083: Updating apps](/adr/0083-app-updates/)
- [ADR-081: Trying the community apps](/adr/0081-catalogue-checks/)

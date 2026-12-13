---
title: Templates
description: Deploy an app and its databases in one step from the built-in templates or from community catalogues.
sidebar: { order: 4 }
---

A template deploys an app together with its databases. Pick one in the dashboard (**Create → Template**), or use the CLI.

```sh
slip templates                       # list the templates
slip templates show ghost            # what it runs, and its inputs
slip templates deploy --project blog --domain blog.example.com ghost
slip templates deploy --domain n8n.example.com --set KEY=VALUE n8n
```

`--domain` is where the app answers. `--set` gives other inputs, which `slip templates show` lists. Add `--project`, `--environment` and `--name` to say where it goes.

Passwords and keys that Slipway generates are printed once, when the app is deployed. Keep them. Slipway never shows a secret again.

A template is deployed once per environment, because its services have fixed names. Put a second copy in another environment or project.

## Maintained templates

Twenty templates are built in: Plausible, Umami, Ghost, WordPress, n8n, Uptime Kuma, Gitea, Vaultwarden, RustFS, Metabase, Grafana, Nextcloud, Directus, listmonk, NocoDB, Meilisearch, PocketBase, Excalidraw, Mattermost and Paperless-ngx.

Each is a `slipway.toml` kept in the repository's [templates folder](https://github.com/Disdemon/Slipway/tree/main/templates). CI deploys every one each week, and Renovate keeps their images current. Their databases are Slipway's own, so they are backed up.

```sh
slip templates --verified            # only these
```

## Community catalogues

About 180 more templates come from catalogues. They appear in the same gallery, marked **Community · untested**. Slipway's own catalogue is converted from Coolify's templates and kept in the repository's [catalogue folder](https://github.com/Disdemon/Slipway/tree/main/catalogue).

Community templates are not tested. Before you deploy one, look at what it runs:

```sh
slip templates --community
slip templates show slipway/plane      # catalogue/template: images, volumes, ports
slip templates deploy --untested --domain plane.example.com slipway/plane
```

The dashboard shows the same warning, with the template's file open, and the button reads **Deploy untested template**.

### Manage catalogues

Admins choose where templates come from, under **Settings → Template catalogues**, or:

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
- If a fetch fails, the last copy that loaded is kept and the error is shown.

## Learn more

- [ADR-021: Templates](/adr/0021-templates/)
- [ADR-038: Community templates](/adr/0038-community-templates/)

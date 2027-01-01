# Templates

Maintained apps DokForge deploys in a step, with their databases: in the
dashboard under **Create → Template**, or with
`dok templates deploy --project P --domain app.example.com <template>`.
Each folder is one template, built into `dokd`. Between two releases, servers
fetch the ones that changed on main and passed their test. See
[ADR-021](../docs/adr/0021-templates.md) and
[ADR-123](../docs/adr/0123-templates-between-releases.md).

## A template

`dokforge.toml` is what it deploys, as [ADR-020](../docs/adr/0020-dokforge-toml.md)
describes, with:

- `{{domain}}` and the template's other inputs filled in, in strings;
- no `project`: it is deployed into any project;
- services named after the template (`gitea`, `gitea-db`), the main one
  exactly so;
- volumes named after the service that mounts them (`gitea-data`):
  volumes are shared by name within an environment, so another app's
  `data` would be this one's too;
- every image pinned to a version (`ghost:6.83.0-alpine`), or to a digest
  for an image that only publishes `latest`;
- the app's own URL from `${{name.DOKFORGE_PUBLIC_URL}}`, and a database's
  host from `${{name-db.DOKFORGE_PRIVATE_HOST}}`.

`template.toml` describes it:

```toml
title = "Directus"
description = "One sentence."
category = "CMS"
website = "https://directus.io"
# Only if an older DokForge would load it and get it wrong: the release it needs.
# A setting an older one does not know needs no such line.
needs = "v0.6.0"
# Generated secrets the person needs, shown once when it is deployed.
show = ["directus.ADMIN_PASSWORD"]
notes = """
What to do once it is deployed; {{domain}} and other inputs are filled in.
"""

# Inputs besides domain, which every template has. kind is domain, email
# or text.
[[inputs]]
key = "admin_email"
label = "Admin email"
kind = "email"

# Secrets made for each service when it is deployed, as hex:N or base64:N
# (N random bytes) or alnum:N (N letters and digits). Each must be in the
# service's secrets = [...] in dokforge.toml.
[generate.directus]
SECRET = "alnum:48"
ADMIN_PASSWORD = "alnum:24"

# What the deploy test fetches at the domain: an answer below 400 (or
# status), whose body has contains.
[check]
path = "/server/ping"
contains = "pong"
```

## Testing

`go test ./templates` checks every template renders into a dokforge.toml
DokForge runs without warnings. The **Templates** workflow deploys the
templates a pull request changes on a fresh server and runs their checks;
every Monday it deploys all of them, and opens an issue when one fails.
Run it yourself, as root on a disposable Linux machine with Docker:

```sh
for c in dokd dok-agent dok; do CGO_ENABLED=0 go build -o "dist/$c-linux-amd64" "./cmd/$c"; done
sudo deploy/test-templates.sh dist umami gitea
```

Renovate opens a pull request when a template's image has a new version;
the workflow deploys it before it is merged.

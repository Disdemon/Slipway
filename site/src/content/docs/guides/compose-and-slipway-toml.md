---
title: Compose and slipway.toml
description: Deploy a Docker Compose file or a slipway.toml as a stack, and export or eject an environment.
sidebar: { order: 3 }
---

You can describe a set of services in a file and let Slipway apply it. Two formats work: Docker Compose, and Slipway's own `slipway.toml`.

## Docker Compose

```sh
slip compose up -f compose.yaml                                  # a file on your computer
slip compose up --git https://github.com/you/app                 # a file in a repository
slip compose up --git https://github.com/you/app --branch main --path deploy/compose.yaml
```

Add `--project`, `--environment` and `--name` to say where the stack goes and what it is called. In the dashboard, use **Create → Compose file**.

Each Compose service becomes a Slipway service, so deploys, rollbacks, logs, domains and previews work on it as on any other. The stack is the file plus the services it made.

From a repository, with `--git`:
- the default file is `compose.yaml`, `compose.yml`, `docker-compose.yaml` or `docker-compose.yml` at the root;
- `build:` services build from the same repository. A pasted file (`-f`) cannot build, so those services are left out;
- `${VARIABLES}` come from the `.env` file beside it, and `env_file:` files are read from the repository;
- a push to the branch applies the file again.

In the dashboard you can give a stack a `.env` file of its own. It is kept as secrets, used each time the file is applied, and wins over the one in the repository. `env_file: .env` gets these values too.

Domains come from the `slipway.domains` and `slipway.port` labels, or from Traefik `Host(...)` rules.

Services can [share a domain](/guides/domains-and-https/#several-apps-on-one-domain) with Traefik's `PathPrefix(...)`: the service with the rest of the host gets the domain, and the others their paths of it. A `stripprefix` middleware cuts the path off. If no service has the rest, the one with the shortest path gets all of the domain, with a warning. `PathRegexp` is left out with a warning. Applying the file again replaces the domain's paths and keeps its password, redirects and headers.

### What converts

A `postgres`, `mysql`, `mariadb`, `mongo` or `redis` service with a password becomes a database that Slipway runs and backs up. Its passwords become its secrets.

Whatever Slipway cannot run is left out with a warning on the stack. Examples are single files and system folders of the server, `healthcheck`, `networks` and build secrets read from files. Names Slipway does not allow, such as `worker_jobs`, are changed (`worker-jobs`) with a warning. Only a file that does not parse, or has no service Slipway can run, is refused.

A folder of the server that belongs to an app, such as `./data:/app/data`, becomes a volume of a new app, which you can [back up](/guides/backups-and-restores/#volume-backups). It starts empty, and the warning on the stack names the folder. In a repository a folder beside the file is most likely part of the repository, so it becomes a volume only if it is called something like `data`, `storage`, `uploads`, `media` or `backups`. An app that is there already stays as it is. To give it one, use a named volume, such as `data:/app/data`.

`depends_on` works as it does in Compose: with `condition: service_healthy` or `service_completed_successfully` the app [waits](/guides/deploying/#wait-for-other-apps). A service that others wait for to complete [runs once](/guides/deploying/#apps-that-run-once), as does one with `restart: "no"` that has no ports and that nothing depends on. Add `x-slipway-run-once: true` to say so of any other. A service with `deploy.replicas: 0` is left out. `deploy.update_config.order: stop-first` has the [old version stop before the new one starts](/guides/deploying/#apps-that-must-never-run-twice).

`build.args` become [build variables](/guides/environments-and-variables/#build-variables-and-build-secrets): build only, unless the service's `environment` has the name too. A `build.secrets` entry whose top-level secret is read from `environment` becomes a build-only secret of the same name, which you set with `slip env set --secret` after the first apply. The build mounts it as before.

A text file mounted from beside the Compose file, such as `./nginx.conf:/etc/nginx/nginx.conf`, becomes one of the service's [config files](/guides/deploying/), as do `configs`. The Compose file has to come from a git repository for that: a pasted one has no files beside it, so add them under **Config files** in the service's **Settings**.

### The file wins, but never deletes

Applying a file makes or changes each service to match it. What the file does not say stays as it was. A service the file no longer has keeps running, marked as removed from the file, until you remove it with `slip rm`. Removing a stack keeps its services. A stack never takes over a service it did not make.

```sh
slip compose                 # list stacks
slip compose show web        # a stack's file, warnings and removed services
slip compose apply web       # apply it again
slip compose rm web          # forget the stack; its services keep running
```

## slipway.toml

A `slipway.toml` describes a project in Slipway's own terms: services from a folder, a repository or an image, databases with backups, domains, health checks, and secrets by name.

```toml
project = "shop"

[services.web]
build = "."                         # this folder, uploaded by slip up
domains = ["shop.example.com"]
env = { DATABASE_URL = "${{db.DATABASE_URL}}" }
secrets = ["STRIPE_KEY"]            # set with slip env set --secret
memory = "512M"                     # limits: memory and cpus
reserve_memory = "256M"             # kept for it on its server; reserve_cpus too
health = { path = "/healthz", timeout = "90s" } # restart = false leaves it alone when it goes wrong
pre_deploy = "npm run migrate"      # before each new version gets traffic
pre_deploy_timeout = "20m"          # 10m if left out
autoscale = { min = 2, max = 6, cpu = 70 } # more replicas while it is busy; or a number: replicas = 3
sleep_after = "30m"                 # stop it while nobody visits; "never" turns that off
wait_for = ["db", "setup"]          # start a new version only once these are ready

[services.setup]
build = "."
command = ["npm", "run", "seed"]
run_once = true                     # once per deploy, then it stops
run_once_timeout = "30m"            # 1h if left out
run_once_retries = 3                # tries again when it fails; 0 if left out

[databases.db]
engine = "postgres"
version = "17"
backup = "daily"                    # hourly, daily or weekly
keep = 14

[databases.files]
engine = "garage"                   # file storage; the only one that takes domains
domains = ["files.example.com"]
```

A service built from source can give variables to its builds. Name them in `build_env` (build and containers) or `build_only`:

```toml
[services.web]
build = "."
env = { NEXT_PUBLIC_API = "https://api.example.com" }
secrets = ["NPM_TOKEN"]
build_env = ["NEXT_PUBLIC_API"]
build_only = ["NPM_TOKEN"]
```

With neither key, a service keeps the scopes it has. With either, the two replace them.

A service built from a repository can list `watch = ["services/api/**", "!**/*.md"]`, the [paths a push must change](/guides/deploying/#watch-paths) to build it. Leaving `watch` out keeps what the service has, and `watch = []` clears it.

With `wait_for_ci = true`, a pushed commit of the repository is built only once its [CI passed](/guides/deploying/#wait-for-ci), waiting at most `ci_timeout` (such as `"30m"`, 1h if left out) and at least `ci_min_wait` after the push (2m if left out). `wait_for_ci = false` turns it off; leaving it out keeps what the service has.

A service's `domain_rules` send [paths of a domain to other services](/guides/domains-and-https/#several-apps-on-one-domain), and give it [redirects, password users and response headers](/guides/domains-and-https/#redirects-passwords-and-headers). Passwords are never in the file.

`stop_first = true` is for [an app that must never run twice](/guides/deploying/#apps-that-must-never-run-twice), such as a chat bot. Leaving it out keeps what the service has, and `false` turns it off.

`site = true` serves an app that is only files [without a container](/guides/deploying/#websites-without-a-container). `site_folder` and `site_fallback` (`index` or `not_found`) can be left out if the build finds them. As above, leaving `site` out keeps what the service has, and `false` turns it off.

`trace = true` has [the app's requests followed](/guides/following-requests/). `trace_every = 16` follows one in 16, and `trace_language` (`node`, `python`, `java`, `dotnet` or `own`) says what it is written in if Slipway does not find out. Leaving `trace` out keeps what the service has, and `false` turns it off.

A few images need another program to start, or another user. `entrypoint = ["/app/start.sh"]` replaces the image's entrypoint, with `command` as its arguments, and `user = "1000:1000"` says who the app runs as.

Fewer still need something of their container:

```toml
[services.search]
image = "opensearchproject/opensearch:2"
work_dir = "/usr/share/opensearch"
hostname = "search-1"                       # what it calls itself
hosts = { "host.docker.internal" = "host-gateway", ldap = "10.0.0.5" }
limits = { nofile = "65536", memlock = "-1" } # or "soft:hard"; -1 is none
no_new_privileges = true
drop_capabilities = ["ALL"]
keep_capabilities = ["CHOWN", "SETUID"]
```

`hosts` are names only this app knows, each with an IP address or `host-gateway` for its server. Rights can only be taken away: a file that asks for more than containers normally have, such as `NET_ADMIN` or `privileged`, does not get them. The matching keys of Compose files are `working_dir`, `hostname`, `extra_hosts`, `ulimits`, `security_opt`, `cap_drop` and `cap_add`.

Services that name the same volume [share its files](/guides/deploying/).

An unknown key is an error with its line number, so a typo cannot silently change production. Secrets are named, never valued. A named secret that is not set is a warning that prints the command to set it.

Text files the app needs, such as a web server's configuration, go under `files`: the path of each in the app, and the variable or secret that holds its content.

```toml
[services.proxy]
image = "nginx:1.27"
files = { "/etc/nginx/nginx.conf" = "NGINX_CONF" }

[services.proxy.env]
NGINX_CONF = """
events {}
http { server { listen 80; } }
"""
```

```sh
slip validate                # check ./slipway.toml without applying it
slip up                      # apply it; folders it builds are uploaded
slip up -f other.toml --project shop --environment staging
slip up --prune              # also remove services the file no longer has
slip up --detach             # do not wait for the builds and deploys
```

`slip up` makes the project if it does not exist. It then waits until everything it built and deployed is up, and ends with an error if something is not, so a CI job fails when a deploy does. `--wait 10m` sets how long it waits, 30 minutes if you do not say. It does not wait for services that [wait for CI](/guides/deploying/).

`--prune` removes the services the file dropped, and their data. It asks first. `--yes` skips the question. If anything failed, nothing is removed.

### What is uploaded

A service with `build = "folder"` is built from that folder. An unchanged folder is not built again. These stay behind:

- `.git`, and what the `.gitignore` files name, from the root of the repository down to each folder.
- `.env` files, such as `.env` and `.env.local`, as they often hold secrets. `slip up` says which. Set what the app needs with `slip env set`.
- `node_modules`, as the build installs its own.

A `.slipwayignore` is used instead of the `.gitignore` files in its folder and above. It has the same format, and a `!` brings something back:

```text
docs/
!dist/
!.env.production
```

Links to elsewhere in the repository are followed, so a folder can share code with its neighbors. `slip up` names links that lead out of the repository, and scripts with Windows line endings, as both tend to break a build.

### Apply on push

Keep the file in a repository and apply it on every push to its branch:

```sh
slip compose up --git https://github.com/you/shop --path slipway.toml
```

The repository is then the source of truth. Changes made in the dashboard are not written back to git.

## Export and eject

```sh
slip export --project shop -o slipway.toml   # an environment as a slipway.toml, to commit
slip eject --project shop                    # a folder that runs it without Slipway
slip eject --project shop --with-secrets -o ./shop-out --force
```

`slip eject` writes a `docker-compose.yml`, a `Caddyfile`, a `.env` and backup scripts. Secrets' values are left blank unless you pass `--with-secrets`. Uploaded sources, Railpack builds, private repositories, pre-deploy commands and health checks cannot be carried over. They are listed as notes. The dashboard's **Export or eject** shows and downloads both.

## Learn more

- [ADR-019: Compose](/adr/0019-compose/)
- [ADR-020: slipway.toml](/adr/0020-slipway-toml/)

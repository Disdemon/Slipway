---
title: Deploying services
description: Run a service from an image or build it from git, deploy it safely, roll it back, and build on every push.
sidebar: { order: 1 }
---

A service is one container (or several replicas of it) that Slipway runs on your servers. You make one with `slip run`, from an image or from a git repository. Every change to it is a **deploy**.

## From the dashboard

Press **Create** in a project, or the `C` key, and type what you want to run. One search covers:

- databases, and [ready-made apps](/guides/templates/)
- your own repositories, once you [connect a git host](/guides/git-providers/)
- every public repository on GitHub
- images on Docker Hub, with their versions to pick from

You can also paste the address of a repository, or the name of an image in any registry. Picking a result opens its form filled in.

For a repository, the address is all you have to give. Slipway looks at it and shows what it found before you press **Deploy**:

- **Port:** the one its Dockerfile names with `EXPOSE`, or the image it is based on. If its Dockerfile names no port, Slipway asks. An app without a Dockerfile is told its port in the `PORT` variable.
- **Address:** a [free one](/guides/domains-and-https/) that works at once. You can use your own domain, or keep the app private.
- **Variables:** those in its `.env.example` or, without one, in its Compose file. Where the app wants a database, Slipway connects one of yours or makes a new one. It makes up random secrets, such as `JWT_SECRET`, and fills in the app's own address. Passwords and `localhost` addresses in that file are only shown as examples. What you leave empty is left out.

The name, branch, folder in the repository and folder to keep are under **More settings**. If the repository has a Compose file, you can deploy that instead. Do that when the app comes in several parts.

Images that anyone can upload are listed last and say so. Check who made one before you run it. A public repository that is not yours is not built again by itself when its owner changes it: press **Deploy** to get a newer version.

Your server sends the search to GitHub and Docker Hub, without anything about you. On a server with no way out to the internet those two are left out, and the rest works.

## From an image

```sh
slip run --name web --image nginx:1.27 -p 8080:80          # publish a port on the server
slip run --name app --image nginx:1.27 --domain app.localhost   # serve it over HTTPS
slip ps                                                    # services, where they run, their status
```

`slip run` creates the service, or replaces it if the name exists in the project. The flags describe the whole service: leaving out `--node` or `--domain` removes an earlier pin or domains. Slipway picks a server for each service. `--node <node-id>` pins it to one. To take an app that keeps files to another server, [move it](/guides/servers-and-scaling/#move-an-app-to-another-server).

Useful flags: `--cpus`, `--memory`, `--reserve-cpus`, `--reserve-memory`, `-e KEY=VALUE`, `-v NAME:/path`, `--project`, `--environment`. A command after `--` replaces the image's command, `--entrypoint` its entrypoint, `--user` says who the app runs as, and `--workdir` the folder it starts in. See `slip run -h` or the [CLI reference](/reference/cli/) for all of them.

In the dashboard, the service's **Settings** tab changes the same things one at a time: the folders it keeps, its server ports, health check, start command, [container settings](/guides/compose-and-slipway-toml/), and [memory and CPU](#memory-and-cpu). Saving one deploys the service and leaves the others as they are.

**Keep your data.** A deploy replaces the app's container, and files inside it go with it. Name the folders to keep under **Storage**, or as **Folder to keep** when you create the app. The image's documentation says which they are. Files a running app already wrote to a folder are not copied when you start keeping it, so set this before you put data in. An app with several replicas cannot keep folders.

**Share files between apps.** Some apps come in parts that use the same files, such as a website and the worker that handles its uploads. When you keep a folder, choose the other app's under **Files** in place of a new one. In a Compose file or `slipway.toml`, name the same volume in both.

- Apps of one environment that share files run on the same server. Slipway puts the second one where the first is. It refuses, and says why, if you pinned it elsewhere or it already keeps files on another server.
- Restoring a backup of shared files stops every app that uses them until it is done.

**Config files.** Some images read a file rather than variables. Add it under **Config files** in **Settings**, or from the command line:

```sh
slip run --name proxy --image nginx:1.27 --file ./nginx.conf:/etc/nginx/nginx.conf
```

Slipway writes the file into the app before it starts, and saving new content deploys the app again. Tick **It holds a password or key** to keep the content secret. The content can use another service's variables, such as `${{db.DATABASE_URL}}`. Text files only, 512 KiB in all. Servers need the agent of this version: [upgrade them](/operations/upgrades/) first.

### Private images

Sign in once to the registry your images are in, and every server pulls them by itself. In **Settings → Registries**, choose GitHub, Docker Hub, GitLab or another registry, and give a user name and a password or access token. You can also do it where you type the image's name, when you create the app. Or from the command line:

```sh
echo "$TOKEN" | slip registry login ghcr.io --username acme-bot --password-stdin
slip registry                       # what Slipway is signed in to
slip registry logout ghcr.io
```

Only Admins can. Slipway checks the password with the registry before it saves it, and never shows it again. A sign-in is used for every image it covers: apps, Compose files, templates, cron jobs, [newer versions of a tag](#newer-versions-of-the-same-tag), and the private images a build starts from.

- **Several accounts on one registry.** Give a part of it as the address, such as `ghcr.io/acme`. The longest address that covers an image is used. A build signs in once for each registry: with the sign-in for the whole registry if there is one, else with the one named after the owner of the repository it builds.
- **Everyone who may deploy can use it**, in any project. Use a token that only reads, of an account that reaches only what Slipway should run.
- **When a token expires**, what runs keeps running, and the next deploy that has to pull says that the registry refused it. Sign in again to the same address to replace the password. Nothing is deployed by that.
- **A registry only your servers can reach** cannot be checked first: choose **Save without checking**, or add `--unchecked`.

Registries need https. Amazon ECR does not work, because its passwords stop working after 12 hours. Servers need the agent of this version: [upgrade them](/operations/upgrades/) first.

## From git

```sh
slip nodes builder <node-id>        # let this server build images from git
slip run --name site --git https://github.com/you/site --domain site.localhost
slip deploy site                    # build the head of the branch again and deploy it
slip deploy --commit <full-sha> site
slip builds site                    # build history; --log N shows one build's log
```

A service built from git needs at least one builder. In the dashboard, the first app from git chooses one for you, and the Servers page changes it. A builder runs BuildKit, capped at `--cpus` and `--memory` for all builds together (half the server by default). `slip nodes builder --off <node-id>` stops it, once no service built from git runs on it. Builders keep the images they build in a private registry, so the service can run on any server. See [Servers and scaling](/guides/servers-and-scaling/).

Flags for git services:
- `--branch` (default `main`)
- `--context`: a folder of the repository to build in
- `--dockerfile`: the Dockerfile's path (default `Dockerfile`)
- `--builder auto|dockerfile|railpack`

Slipway builds the head of the branch when the service is new or its source changes.

### Zero-config builds

With `--builder auto` (the default), Slipway builds the repository's Dockerfile. When there is none, [Railpack](/adr/0018-zero-config-builds/) detects the language (Node, Python, Go, PHP, Ruby, Java, static sites and more) and builds it. Railpack images listen on `PORT=80`. Set a `PORT` variable if a domain routes to another port. Use `--builder dockerfile` or `--builder railpack` to choose one way.

Builds get no variables unless you mark them for the build. See [build variables and build secrets](/guides/environments-and-variables/#build-variables-and-build-secrets).

A start command of your own, and the command of a cron job, work on these images as on any other, arguments included.

### Cancel a build, and how long one may take

```sh
slip builds cancel site       # the build that waits or runs; or give its number
slip builds limit site 2h     # stop a build of this app after two hours
```

In the dashboard, a build that waits or runs has **Cancel build** next to it, and the limit is **Time limit** under a service's source. Nothing is deployed when a build is canceled or stopped: the app keeps running what it ran.

A build may take an hour unless you set another limit, from a minute to a day. One that hangs would hold up the builds behind it.

If the server that builds goes offline, builds that wait go to another server that builds. Without another they wait for it, and fail after a day.

## Websites without a container

A landing page, documentation or a single-page app is only files once it is built. Slipway can serve those itself, so no program of yours runs, uses memory or crashes.

When a build finds that an app is only files, its page suggests it. Choose **Serve without a container**. Or go to Settings → Website, use `slip run --site`, or write `site = true` in `slipway.toml`.

```sh
slip run --name docs --git https://github.com/you/docs --domain docs.example.com --site
slip run --name page --image you/page:1 --domain page.example.com --site --site-folder /usr/share/nginx/html
```

| Settings → Website | `slip run` | `slipway.toml` | What it does |
| --- | --- | --- | --- |
| Without a container | `--site` | `site = true` | Serves the app from its files. |
| Folder of the website | `--site-folder` | `site_folder` | The folder in the built app that has `index.html`. Slipway finds it when it builds your repository without a Dockerfile. Otherwise give the path, such as `dist` or `/usr/share/nginx/html`. |
| When a page does not exist | `--site-fallback` | `site_fallback` | `index` shows the home page, `index.html`, which is right for single-page apps. `not_found` shows your `404.html`. Left out, it is what the build found, or else `not_found`. |

Deploys, history, rollback, previews, domains and replicas work as for any app. A new version replaces the old one in one step. If the folder has no `index.html`, the deploy fails and the old version stays online. Scripts of the version before stay available, for visitors who still have its page open.

What it cannot do:

- It has no console, no output and no private address. Requests are still in its Logs and Metrics.
- It cannot have volumes, config files, server ports, a start command, a pre-deploy command or automatic scaling.
- Rules in the image's own web server, such as redirects in an `nginx.conf`, no longer apply. Set them under the app's [Domains](/guides/domains-and-https/#redirects-passwords-and-headers). Slipway does not suggest this for a repository with its own Caddyfile.
- Files whose name starts with a dot are not served, except `.well-known`.
- If a [path of another app's domain](/guides/domains-and-https/#several-apps-on-one-domain) leads to it, both must be on the same server.
- Servers with an older agent cannot serve it. Upgrade them first: until then its deploys there fail and say so.

To go back, choose **In a container** in the same place, or `site = false` in `slipway.toml`.

## Health-gated deploys

The new version takes traffic only after it passes its health check. If it fails, the old version keeps serving and the service rolls back to it.

```sh
slip run --name app --image you/app:2 --domain app.example.com \
  --health-path /healthz --health-port 8080 --health-timeout 90s
```

- `--health-path`: an HTTP path that must answer 2xx or 3xx.
- `--health-port`: the container port to check. By default it is the domain's port, or the first published port.
- `--health-timeout`: how long the new version has to pass (default 60s).
- `--health-restart=false`: leave the app alone when it goes wrong later. See [below](#when-a-running-app-goes-wrong).

Without a path, Slipway checks the domain's port (any answer below 500), or connects to the first published port. With nothing to check, it requires the container to still run after 5 seconds.

`slip run` waits for the outcome, and ends with an error if the deploy fails or is not done in time. `--detach` returns at once. Running the same spec again retries a failed deploy. A service with host ports or volumes stops the old container first, so it has a short outage. Others start the new container beside the old one.

### Apps that must never run twice

A chat bot that runs twice answers everything twice. For an app like that, turn on **Stop the old version before the new one starts** under Settings → Deploying → Replacing the old version, or use `slip run --stop-first`, or `stop_first = true` in `slipway.toml`. It counts from the next deploy on.

- The app is down from when the old version stops until the new one is up. If the new one fails its health check, the old one starts again.
- Set its [replicas](/guides/servers-and-scaling/) to 1. With more, each replica stops before its own successor starts, and the others go on running.
- To change its server, use `slip move`, which waits until the old server has stopped it. Pinning it to another server is refused, as it would run on both for a moment.
- Its [pre-deploy command](#pre-deploy-command) still runs beside the old version.
- Every server it runs on needs an agent that knows the setting. Until you upgrade an older one, its deploys fail and say so.

### When a running app goes wrong

Slipway keeps checking an app that has a health path or a domain, every 30 seconds:

- **It stops answering:** after a minute it is restarted. A health path must answer 2xx or 3xx. For the home page of a domain, any answer will do. After 5 restarts that did not help, Slipway leaves it running and the alert stays.
- **It keeps crashing:** after 15 crashes in 15 minutes it is stopped for 5 minutes, then tried again, for as long as it takes. Your next deploy starts afresh.
- **It runs out of memory:** the service says so, with its limit, instead of showing exit code 137.

The service's page, `slip ps` and [alerts](/guides/logs-metrics-alerts/#alert-rules) tell you what happened. To leave an app alone, clear **Recover it when it goes wrong** in its settings, or set `restart = false` under `health` in `slipway.toml`. That deploys nothing. Databases are never restarted or paused.

## Memory and CPU

An app may use all the memory and CPU that is free on its server, until you set a limit:

```sh
slip run --name app --image you/app:2 --memory 512m --cpus 1 --reserve-memory 256m --reserve-cpus 0.5
```

- **Memory limit:** an app that goes over it is stopped and started again, and its page says so. Leave room above what it normally uses.
- **CPU limit:** an app at its limit gets slower, and keeps running.
- **Reserved memory and CPU:** what its server keeps for it when other apps want more. Reserve some for what matters most, such as your database. Slipway puts a new service on a server that has room for it. Reserved CPU is a share of a busy CPU, not an exact amount.

**Memory and CPU** in the service's **Settings** shows what it uses now, and the most in the last 7 days. After about a day of measurements it also suggests a memory limit: one and a half times that most. `slip metrics` says the same.

A server that has been asked to reserve more than it has says so on the **Servers** page and in `slip nodes`. The apps still run, but it cannot keep what it promised to all of them.

Reservations need the current agent. An older one refuses to deploy a service that has some, and says so.

## Pre-deploy command

A pre-deploy command runs once per deploy, after the image is built and before the new version gets traffic. Use it to apply database migrations.

```sh
slip run --name app --image you/app:2 --domain app.example.com --pre-deploy 'npm run migrate'
slip pre-deploy app 'python manage.py migrate'   # set or change it on a service; --remove takes it away
slip pre-deploy --timeout 30m app 'bin/rails db:migrate'
slip deploys --output 4 app                      # what deploy 4's command printed
```

In the Control Center it is under a service's **Settings**. In `slipway.toml` it is `pre_deploy`, with an optional `pre_deploy_timeout`.

- It runs in a container of its own, made from the new image, with the service's variables, secrets, volumes and private network. It publishes no ports. A command with shell syntax, such as `&&`, runs in a shell.
- The old version keeps serving while it runs. If it exits with anything but 0, or runs longer than its timeout (10 minutes by default, at most 1 hour), the deploy fails, nothing of the new version starts, and the service rolls back.
- Every new deploy runs it, including a redeploy, a manual rollback and a [preview environment](/guides/previews/). Slipway's own automatic rollback does not.
- With replicas, one server runs it and the others wait. If that server goes offline, the deploy waits for it for as long as the command may run before another server takes over.
- Changing only the command or its timeout runs it, and replaces no containers.
- A [volume backup](/guides/backups-and-restores/) that stops the service waits for a running command to end first.
- [Cron runs](/guides/cron-and-shell/#runs-wait-for-a-pre-deploy-command) of the service wait for it, so a job does not run new code against the old schema.
- **Upgrade your servers first.** A server whose agent is too old to run pre-deploy commands fails the deploy, and says which server it is.

Two things to watch:

- **Migrations must work with the running version.** The old code keeps serving against the new schema until the new version has taken over, and Slipway does not undo a migration when a deploy fails or is rolled back. Add columns in one release and remove the old ones in a later one.
- **Previews run it too.** A preview gets an empty copy of a database Slipway runs, and never the base's secrets. But a plain variable that points at a database elsewhere still does, so a pull request's migration would run against it. Keep such URLs as secrets, or [override them for previews](/guides/previews/#variables-and-overrides).

## Apps that run once

Some apps do one job and stop, such as one that fills a database or makes a storage bucket. Tell Slipway, and it does not start them again when they are done:

```sh
slip run --name setup --image you/app:2 --once --once-retries 3 --once-timeout 30m -- npm run seed
```

In the Control Center, choose **Once per deploy** under **How it runs** in the app's **Settings**.

- Each deploy runs it once. The deploy has succeeded when it stops with exit code 0, and failed when it stops with another or takes longer than its time limit: 1 hour by default, at most 24.
- It is tried again after a failure only as often as you say, up to 20 times.
- **Run again** runs it once more. If it still runs, that run is stopped first.
- Its logs stay until the next deploy.
- It has no domain, server ports, replicas or pre-deploy command, and Slipway does not roll it back when it fails.

For a command of the app's own image, a [pre-deploy command](#pre-deploy-command) is simpler. For something every hour or night, use a [cron job](/guides/cron-and-shell/).

## Wait for other apps

A new version can wait until other apps of its environment are ready:

```sh
slip run --name app --image you/app:2 --wait-for db --wait-for setup
```

It starts once the latest deploy of each has gone well: healthy, or finished if it runs once. Until then the old version keeps running, and the app's page says what it waits for. If one of them fails, the deploy stays where it is and goes on by itself after you deploy that one again.

In the Control Center it is **Wait for other apps** in the app's **Settings**, and in `slipway.toml` it is `wait_for`. Changing it deploys nothing. [Cron jobs](/guides/cron-and-shell/) do not wait.

Both need the current agent. A server with an older one fails the deploy, and says which server it is.

## Review changes before they deploy

What you save in the dashboard does not deploy at once. Variables, the image, limits, the health check, commands, kept folders, server ports and config files wait, and a bar at the top of the project says how many changes there are.

**Review and deploy** lists each one with its old and new value, who made it, and which services will restart or be built again. You can take a single change out, discard them all, or say what the deploy is for. Then they deploy together: each service once, with everything that changed for it. If one of them cannot be deployed, none is, and the window says why.

- Secrets are listed by name only.
- What waits is a difference, not a copy. A change someone makes meanwhile, such as with `slip`, stays.
- If something changed while you were reviewing, Slipway shows you the new list before it deploys.
- Domains, replicas, maintenance pages, backups and how git pushes are handled take effect at once, as do new services, redeploys, rollbacks and pushes to git.

To deploy as you save instead, turn off **Review changes before they deploy** in the project's **Settings**. Each environment has its own switch. Previews never wait.

`slip` and the API deploy at once, whatever the switch says. To see and deploy what waits from a terminal:

```sh
slip changes --project shop                               # what waits, and what it does
slip changes deploy --project shop --message "New prices"
slip changes discard --project shop web                   # only those of one service
```

## Redeploy, history and rollback

```sh
slip redeploy app          # a deploy again, with fresh containers
slip deploys app           # deploy history
slip rollback app          # back to the previous deploy that succeeded
slip rollback --to 4 app   # or to a specific one
```

A rollback is a new deploy, health-checked like any other. Slipway keeps the last 3 deploys' images on each server so rollbacks stay quick.

The newest 100 builds and deploys of a service stay listed, and all of the last 90 days. The output of a build or a pre-deploy command is removed after 90 days. Whatever a rollback needs stays.

### When a deploy fails

The service keeps running what it ran. Open the failed deploy under **Deployments** to see why: what its health check said, and the end of what the new container wrote before Slipway removed it. `slip run`, `slip up` and `slip deploy` print the same, so a CI job shows the reason too. Later:

```sh
slip deploys --output 12 app   # what deploy #12 wrote
```

### Newer versions of the same tag

A server uses the copy of an image it has, so a redeploy of `app:latest` runs the same version again. To get a newer one, choose **Get the newest version** in the service's menu, or run:

```sh
slip redeploy --newest app
```

Slipway asks the registry which version the tag names now and deploys exactly that one, on every replica. A rollback then brings back the version that ran. An image whose version was never looked up comes back as its tag only.

In the Control Center, a service's page has the same history, build logs, and buttons to redeploy, build and roll back. **Restart** in the menu of a service on the project's map is the same as a redeploy: new containers of the same version, which take over once they are healthy.

### Build from somewhere else

To build a service from another repository, branch or folder, change its **Source** in the service's settings. Its variables, domains and everything else stay. It builds at once, and runs what it ran until the build is done. A service that runs an image can be built from git from then on in the same way.

## Build on every push

```sh
slip webhook site
```

This prints a webhook URL and a secret for the repository. Add them in the repository's webhook settings. A push to the service's branch then builds and deploys.

Git hosts deliver late now and then, or again when you ask them to. Slipway asks the host where the branch is, so an older push does not replace a newer one, and a pull request that was closed gets no preview back.

slipd must be reachable from the git host. Serve the webhook route on its own listener, behind HTTPS:

```sh
slipd --hooks-addr :8080 --public-url https://slip.example.com
```

Only the webhook routes are served on `--hooks-addr`, so it can face the internet while the API stays private. The installer sets `--public-url` for you.

## Deploy from another tool

A deploy link lets the tool that builds your app say that a new version is ready. Make one under **Settings → Deploy link** of a service, or with:

```sh
slip deploy-link web
```

Then call it at the end of your build:

```sh
curl --fail -X POST "https://slip.example.com/hooks/deploy/…"
```

| The service | What a call deploys |
|---|---|
| Runs an image | The newest version of its tag, or another tag of the same image with `?tag=1.4.2` at the end |
| Is built from git | The newest commit of its branch |

- The answer comes at once, with the number of the deploy or build. It does not wait until that is done.
- Only a POST request deploys. Opening the link in a browser does nothing.
- Anyone who has the link can deploy this one service, and nothing else. Keep it with your build tool's secrets. **Replace** makes a new link and stops the old one.
- A link works 5 times in a row, then once every 10 seconds.
- Copies of a service do not get its link, and databases have none.

Like the webhooks above, the link must be reachable from the tool that calls it.

## Watch paths

In a repository that holds several services, a push to the branch builds all of them. Watch paths say which files each service cares about, so a push builds only the ones it changes:

```sh
slip run --name api --git https://github.com/you/shop --context services/api \
  --watch 'services/api/**' --watch 'libs/**' --watch '!**/*.md'

slip watch-paths web                               # show them
slip watch-paths web 'web/**' 'libs/**'            # replace them; builds nothing
slip watch-paths --clear web                       # build on every push again
```

In the dashboard, they are **Watch paths** under a service's source. In `slipway.toml`, they are `watch`.

- Paths are relative to the repository's root, not to `--context`.
- `*` matches within a folder and `**` crosses folders. A plain path, such as `libs/auth`, also names everything under it.
- `!PATH` leaves files out, and wins over the other paths. With only `!` paths, everything else is watched.
- Quote them, so your shell does not expand them.

A push is compared with the commit each service was last built from, not only with the push before it. A change that was skipped, whose delivery never arrived, or that was made before you watched its folder is built with the next push.

Only pushes and pull requests are filtered. Changing a [build variable](/guides/environments-and-variables/#build-variables-and-build-secrets) builds the running commit again, whatever it touched.

A skipped service shows why in the delivery's answer (`skipped shop/web: no watched files changed`) and on the project's **Activity** tab, and the commit gets a successful `slipway/web` status.

Slipway builds anyway when it cannot tell what changed, such as after a force push, when the git host's list of files is cut short or when the host is slow to answer, and when the service has no image yet or its last build did not succeed. `slip deploy` always builds.

Comparing two commits asks the git host's API. A public repository on github.com needs no token for it. On other hosts, without a token or a [connection](/guides/git-providers/), Slipway has only a push's own list, so the push after a skipped one builds.

:::caution
GitLab and Gitea do not say in a push delivery whether it was forced. Without a token, Slipway reads the delivery's own file list, so a force push that drops commits can miss what they changed. Run `slip deploy` after one.
:::

## Skip a deploy from the commit message

A push whose newest commit says one of these, anywhere in its message, builds nothing:

`[skip deploy]`, `[deploy skip]`, `[skip slipway]`, `[skip ci]`, `[ci skip]`, `[no ci]`

It also leaves the `slipway.toml` and Compose stacks of the repository as they are, and puts no status on the commit, since nothing was checked. The change is not lost: the next push that builds includes it, and it counts for watch paths. Note that a squash merge can carry a marker from one of the commits it squashed.

## Wait for CI

A service can hold a pushed commit until your repository's CI has passed on it:

```sh
slip run --name api --git https://github.com/you/shop --wait-for-ci
slip wait-for-ci web on                  # for a service you already have
slip wait-for-ci --timeout 30m web on    # give up after 30 minutes (default 1h)
slip wait-for-ci --min-wait 5m web on    # give checks 5 minutes to report (default 2m)
slip wait-for-ci web off
```

In the dashboard it is **Wait for CI** under a service's source. In `slipway.toml`, it is `wait_for_ci`, `ci_timeout` and `ci_min_wait`.

- **Every** status and check the git host reports on the commit must succeed: GitHub commit statuses and check runs, GitLab jobs and external statuses, Gitea, Forgejo and Bitbucket commit statuses. Skipped and neutral checks pass, as does an optional manual job on GitLab nobody started. A failed job fails the commit even with `allow_failure`. Slipway's own statuses do not count.
- The commit is built after CI passes, not alongside it, and no sooner than the **minimum wait** after the push: 2 minutes by default, 30 seconds to 1 hour. A CI server outside your git host can post its first status minutes after a quick lint check has passed, so set it longer than your slowest check takes to appear. Slipway also waits 30 seconds after the last check passes.
- A failed check, or a limit that runs out, deploys nothing. The service keeps running what it ran, and the service page, its deployments and the **Activity** tab show **CI failed** with a link to the run. It does not count as a failed deploy. A check that is re-run and passes later does not revive it: push again, or deploy by hand.
- A commit with no checks at all is not deployed after 10 minutes (or the minimum wait if longer, and never after the limit). So if your CI runs only on pull requests, or only for some paths, leave this off.
- A newer push replaces one that is still waiting.
- `slip deploy`, redeploys and rollbacks do not wait. A rollback cancels a commit that is waiting, so it cannot undo the rollback later.
- [Previews](/guides/previews/) wait the same way as their base service.
- A GitHub Actions workflow that has no job 5 minutes after the push is not waited for when other checks passed, since GitHub can list one that will never run.
- [Watch paths and skip markers](#watch-paths) apply first: a `[skip ci]` commit is skipped and never waits.

Only builds wait. A [`slipway.toml` applied on push](/guides/compose-and-slipway-toml/#apply-on-push) changes variables, domains and images at once.

Slipway hears of finished checks by webhook, and asks the host now and then in case one is missed. It needs to be able to read them: see [Git providers](/guides/git-providers/#waiting-for-ci).

## Private repositories and commit statuses

Pass a token on standard input:

```sh
echo "$GIT_TOKEN" | slip run --name site --git https://github.com/you/private \
  --domain site.example.com --git-token-stdin
```

The token reaches private repositories and marks commits with each build's status. To connect a host once instead, see [Git providers](/guides/git-providers/).

## Learn more

- [ADR-006: Health-gated deploys and rollback](/adr/0006-health-gated-deploys-and-rollback/)
- [ADR-058: Recovering running apps, and saying what happened](/adr/0058-recovery/)
- [ADR-121: Websites of files only need no container](/adr/0121-sites-without-a-container/)
- [ADR-007: Builds from git](/adr/0007-builds-from-git/)
- [ADR-018: Zero-config builds](/adr/0018-zero-config-builds/)
- [ADR-017: Registry](/adr/0017-registry/)
- [ADR-071: Sign-ins for private images](/adr/0071-registry-sign-ins/)
- [ADR-065: Reviewing changes before they are deployed](/adr/0065-reviewing-changes/)
- [ADR-128: Ending builds that do not end](/adr/0128-ending-builds/)

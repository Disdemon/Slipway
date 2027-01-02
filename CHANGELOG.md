# Changelog

Each release has a section here, which becomes its release notes: the release
workflow fails for a tag without one. A release that fixes a security problem has a
"### Security" section, and only such a release: DokForge's update message looks for it.

## v0.6.0

Slipway is called DokForge now, and this is its first release under that name. It moves an app
over from Dokploy or Coolify with one press, and puts it back if anything goes wrong. You can
give the dashboard a domain of your own without editing a file, connect Cloudflare in two
steps, and see why a deploy failed.

Look around in the [live demo](https://disdemon.github.io/DokForge/demo/), the real
dashboard on made-up apps, or [install it](https://disdemon.github.io/DokForge/start/install/).

### Before you upgrade

**A server with Slipway v0.5.0 or older cannot be upgraded.** DokForge is installed afresh, and reads
neither Slipway's settings nor its backups. Save what you want to keep from your apps first, then
take Slipway off with the installer of its own release, and install DokForge:

```sh
curl -fsSL https://github.com/Disdemon/DokForge/releases/download/v0.5.0/install.sh | sudo sh -s -- --remove
```

That leaves the data of your apps on the server, in Docker volumes that DokForge does not use.
`--remove --delete-data` deletes it for good.

Good to know:

- **Try it on a spare server first.** DokForge is young. We test moves with a real Dokploy and a real
  Coolify, but on a small server with made-up apps. For Railway and Cloudflare our tests use stand-ins,
  as they do for letting the AI fix a repository and for notifications on a phone. Back up before a
  move, and begin with the app that matters least.
- **An app is offline while it moves over with one press**, so that nothing it saves is lost. In our
  tests that took 9 to 16 seconds. With more data to copy it takes longer.
- **It runs on Ubuntu 22.04, 24.04 and 26.04 and on Debian 12 and 13.** We install it on a new server of
  each, move apps between servers, back up, upgrade and restore.

### Slipway is called DokForge now

- **The new name is DokForge, and the command is `dok`.** All names follow: `dokforge.toml`,
  `DOKFORGE_PRIVATE_HOST` and the other variables, `dokd`, `dok-agent`, `/etc/dokforge`.
  Nothing accepts the old ones.
- **There is a new logo**, a D made of three stacked containers.
- **The teal is gone.** The dashboard, the website and the status pages are black, gray and white, so
  that what fails stands out. Pick a color for the buttons in Settings → Appearance if you want one.

### Security

If you use templates of your own, or from a catalogue you added, your audit log may hold a secret
that somebody typed into one.

- **The audit log kept some secrets in clear.** What you type into a template was left out only if its
  name told that it is a secret, such as `api_key`. One called `smtp_login` was kept, where Admins can
  read it. The names in DokForge's own marketplace all tell, so its apps are not affected. New entries
  leave every one out. Old ones stay, as nobody can change the log: if yours has such a secret,
  change it where it is used. Rows, SQL and files in refused requests are left out now too.
- **Nobody can hold up the dashboard without signing in.** A request that stopped half way stayed
  open for ever, and a made-up report of an uptime probe used hundreds of megabytes.
- **Every change is in the audit log again.** One sent with certain bytes was made but not
  written down.
- **AI changes that need no approval keep to six an hour.** Many at once could go over that.

### The dashboard at your own domain

- **Give the dashboard a domain in Settings → Address**, or with `dok address add`. Until now
  that meant editing a file on the server. DokForge shows the DNS record to add, or sets it itself
  if the domain is at your Cloudflare, gets the certificate, and uses the domain for links,
  webhooks and invitations once it works. The address you installed DokForge with always keeps
  working, so a typing error locks nobody out.
- **At a new address you sign in again**, and a passkey works only at the address it was made at.
  Somebody who tries one elsewhere is told where it works.

### Cloudflare

- **Connecting takes two steps.** Settings opens the page at Cloudflare with the permissions
  filled in, and you paste the token. It says which permission to add by hand for tunnels.
- **You see whether tunnels will work before you turn one on**, and each server's tunnel beside the
  Cloudflare connection. After you changed the token, **Check again** or `dok dns check` looks
  at once.
- **A new domain is suggested** from those you have at Cloudflare.

### Build and deploy

- **See why a deploy failed.** DokForge keeps the end of what the new container wrote, and shows it
  with the deploy. `dok up`, `dok run` and `dok deploy` print it, so a CI job shows the
  reason. Before, it was gone once the deploy was rolled back.
- **Change the repository, branch or folder of an app** in its settings, or go from an image to
  git. Everything else about the app stays.
- **Restart really restarts.** Until now **Restart** and `dok redeploy` said that they were done
  while the same containers ran on. It takes as long as a deploy now.
- **Builds survive a restart** of DokForge or Docker on the server that builds, as in an upgrade.
  They failed before, along with every build that waited.
- **Two pushes at once build the newer commit.** The older one could win. Commits at GitHub and
  the other hosts no longer stay on "pending" when a newer push took over.
- **Cleaning the built-in registry no longer fails builds**, and it deletes the images of
  apps you removed.
- **DokForge goes back to the last working version once.** When that one failed too, it was deployed
  again and again.

### Moving in from Dokploy and Coolify

- **Move an app over with one press**, on a server you share with Dokploy or Coolify. DokForge stops the
  old app, copies its data once more, starts the new one with it, and then switches its domains. Apps
  that use the same database go together. If anything fails, the old app runs again by itself, and
  **Go back** undoes a move that is done. It is on the server's page, and in
  `dok nodes beside --move`.
- **It rather stops than loses something.** An app that keeps files where Dokploy would delete them,
  or that still answers after it was stopped, is not moved, and DokForge says why.
- **An app's own folders on the server become volumes**, in Compose files too. They were left out
  before, and what people saved there was lost at the next deploy. **Copy files** brings them over.
  Apps you have already stay as they are.
- **A copy no longer waits for ever for an app that has the new database open.** After five
  seconds that app is signed out, and signs in again by itself.
- **Database files are not copied while the database runs**, which damaged them. Nothing is
  replaced either when the old folder is empty or its volume is gone.
- **You see what is stopped at Dokploy or Coolify**, and it is not ticked, as it would start here.
  What runs on another server of Dokploy says so, and so do commands it runs on a schedule on the
  server.
- **The switch says whether the old app still runs and how old the copy is.** Before you turn
  Dokploy off, DokForge names what has no backups here.
- **What a copy left out is shown on the Move in page**, and not only on the page of each app.
- **Recreating goes on when you close the page.** Apps without their domains were left behind.
- **You can give the ports back after a clean-up of Coolify's.** It deletes the networks its stopped
  proxy was on, and then that proxy did not start any more. And when DokForge deletes Dokploy or
  Coolify, the networks that those made for your Compose files go too, and so do their own images
  that no container uses.
- **What is left at Coolify has the names you gave it**, and not Coolify's made-up ones. Once Coolify is
  deleted, DokForge tells you that its SSH key still opens the server.

### Dashboard

- **Search finds everything.** `Ctrl K` goes to every tab of a service, every
  section of Settings and every environment, and makes a new service, database, project or server.
- **Paste a whole `.env` file** where a variable's name goes, also for a new service. A variable's
  value can be copied from its row.
- **What you typed for a new service is kept** when the box closes by accident.
- **A build's log can be searched, copied, downloaded and seen over the whole window**, and a
  deploy links to its commit and to what changed since the one before.
- **Apps of the marketplace come with a free address** if you have one server, so they can be
  deployed as they are. With several, the address depends on the one an app goes to.
- **The first time an app is online, DokForge says so**, with its address and what to do next.
- **The dashboard starts faster**: it downloads a fifth less, and a project's page a quarter less.
- **The keyboard keeps its place** when a dialog or a service closes, and no screen is wider
  than a phone.

### Fixed

- One alert rule that cannot be checked, such as when the database is slow, no longer keeps
  all others from being checked. Nobody was told about an app that was down.
- A mistake in DokForge's own work on one app no longer stops it for all apps.
- A copy, a database's console or `dok shell` no longer says now and then that the connection to the
  server was lost when it had just ended well. And a command that quits early gets to say why.
- A slow database no longer holds up the dashboard request by request.
- A clean-up of Docker, such as Dokploy's, no longer stops DokForge from taking over the ports when both
  happen at once, and its web server starts again after one that deleted its network.
- File storage starts on a server that has IPv6 turned off.
- Members limited to some projects see all alerts and AI changes of theirs. Those of other
  projects took up the list.
- Undoing an AI change long after it was made no longer says that DokForge was restarted.
- One of several copies of an app that keeps crashing now says so, instead of "starting".
- Logs no longer show pieces of color codes such as `[31m`.
- The dashboard's own domain uses a wildcard certificate that covers it.
- On a server where Docker has a disk of its own, the disk with the images is watched and cleaned too.
  Docker 29 keeps them elsewhere.

## v0.5.0

This release makes it easier to start with the server you already have. Slipway runs
beside Dokploy or Coolify while you move your apps over one at a time, and it can
recreate your Railway projects too. It also shows why a request is slow, looks after your
databases, serves websites without a container, and works on your phone.

Look around in the [live demo](https://disdemon.github.io/Slipway/demo/), the real
dashboard on made-up apps, or [install it](https://disdemon.github.io/Slipway/start/install/).

### Before you upgrade

Upgrade in **Settings → Updates** or with `slip upgrade latest`. Slipway upgrades
itself and then your servers, a few at a time. If an upgrade fails, it is undone by
itself. After one that worked, **you cannot go back to v0.4.1**, because Slipway's own
database has changed; your apps' databases are not touched. The upgrade restarts
none of your apps and databases.

Good to know:

- **Some of this has had little real use yet.** Moving from Dokploy is tested with a real
  one, but on a small server with made-up apps. For Coolify and Railway our tests use
  stand-ins, as they do for letting the AI fix a repository and for notifications on a
  phone. Back up first, and begin with the app that matters least.
- **Much of this needs upgraded servers**, not only an upgraded Slipway: large backups, backups
  of every database, the stop-first setting, and deploys that survive a restart. If a server was skipped because it was offline, upgrade it later.
- **A domain in a Compose file that Traefik protected stays closed.** Labels such as
  `basicauth` or an allowlist have no meaning to Slipway, and until now it opened such a
  domain to everyone. Now it leaves the domain out and says why, **also for a stack you
  already have, the next time its file is applied**. Put a password on the domain in
  Slipway instead, or name it in the `slipway.domains` label to have it open.
- **`slip up` now waits until everything it deployed runs, and fails if something does not.** A
  CI job that was green while an app was not deployed turns red. `--detach` returns at once, as
  before.
- **`slip up` leaves out more.** It follows every `.gitignore` of the repository, and leaves `.env`
  files and `node_modules` behind. To send one, or a built folder that git ignores, add a line
  such as `!dist/` to a `.slipwayignore`.
- **A build that takes over an hour is stopped.** Give an app that needs longer more time under
  **Time limit**, next to its source, or with `slip builds limit`.
- **An app built without a Dockerfile may start differently at its next deploy**, if its start
  command has several words. Until now only the first word ran; now all of it does.
- **The output of builds is removed after 90 days**, and of builds and deploys older than that the
  newest 100 of each app stay. What runs, and what you can go back to, is always kept.
- **A script that removes servers has to name the data it gives up**, with `--delete-data`, if a
  database or an app's files are on that server.
- **Your alert channels get one more message**, when a new version of Slipway is out.
- **Slipway fetches one more list from GitHub, once an hour:** new versions of the apps it
  tests. It already fetched the list of community apps. Admins can turn off each of them
  in **Settings → Templates**.

### Security

Somebody on your team could do more than their role allows, and a visitor could lock members
out of the dashboard. If others than you can sign in to your Slipway, upgrade soon.

We went through the published security holes of platforms like this one and looked for each of
them in Slipway. These were real, and are closed:

- **Saved secrets could be sent elsewhere.** A Developer could point a service at another git
  server and have its saved token sent there. An Admin could do the same with the mail
  password, a catalogue's token and a sign-in provider's secret. A secret now goes only
  to the address it was given for.
- **An Admin could become the Owner**, by adding a sign-in provider of their own. Only the
  Owner can add an OpenID Connect provider now.
- **Projects could reach into each other.** An image with the right labels passed for another
  project's database, an image built for one project ran in another, and a project called
  `proxy` could read the certificates' keys.
- **A repository's address could lead into the server**, to programs that answer only there or
  to the cloud's own credentials.
- **Guessing at once got past the limit**, and guessing wrong on purpose kept a member out.
- **A removed member kept an open terminal** until they closed it.
- **Viewers could read Compose files**, passwords included.
- **Strangers could fill the audit log** or use up memory with webhooks that lead nowhere.
- **Slipway was built with a version of Go, and one library, that have published holes.** Both are
  updated, and every change is now checked for new ones.

We found these ourselves and know of nobody who used them. What Slipway protects, and how, is
on [Security](https://disdemon.github.io/Slipway/operations/security/).

### Move in

- **Move from Dokploy or Coolify on the server you have.** Install Slipway beside it with
  `--beside dokploy` or `--beside coolify`. The old proxy keeps ports 80 and 443 and hands
  Slipway its visitors, so installing it takes nothing offline. Recreate your apps, copy each
  database and each app's files with a button, and switch one domain at a time, without
  touching your DNS. Every switch can be undone. When everything has moved, Slipway takes over
  the ports and the certificates; all sites are away for a few seconds then. Also as
  `slip nodes beside`.
- **End with only Slipway on the server.** Once Slipway has the ports, it turns the old
  platform off: everything of it stops, nothing is deleted, and one press turns it on again.
  Later it deletes it. Before each step it lists the apps that are only there and the data
  that was never copied, and that data stays unless you tick it.
- **All of a database server comes along.** A copy brings every database on it, not only the
  one the app uses, and names what it leaves behind. It looks for room first, and a restart
  in the middle of copying files no longer leaves half of them.
- **Look before you install, and a clean way out.** `install.sh --check` says what would be
  in the way on a server and changes nothing. `install.sh --remove` takes Slipway off a
  server again, gives ports 80 and 443 back first, and keeps your data unless you say
  otherwise. See
  [On the same server](https://disdemon.github.io/Slipway/guides/moving-in/#on-the-same-server).
- **Move in from Railway.** Give Slipway a Railway token, and it recreates your projects,
  apps, variables, databases and domains on your own server, while everything keeps
  running there. The databases start empty, and you copy their data over with a button.
  References between services keep working, and a scheduled service becomes a cron job.
  It lists what cannot come along, such as files, and sealed variables, which Railway
  shows to nobody. **An app that uses a Railway bucket goes on using it**, so deleting a file
  while you try it out deletes the real one. Under **New project → Move them in**. See
  [Move in](https://disdemon.github.io/Slipway/guides/moving-in/).

### When something goes wrong

We read all of Slipway's code looking for what happens when a server restarts, a connection
drops or two people do something at once, and mended what we found.

- **Backups hold every database.** A backup of a PostgreSQL, MySQL or MariaDB server had only the
  app's main database in it. Now it has all of them, its line names them, and a restore
  brings them all back. A scheduled backup that fails is tried again after half an hour.
- **You hear of a missing backup**, also of an app's files and of Slipway itself. Going back to a
  moment in time shows the times it cannot restore to, instead of failing halfway.
- **A server is not removed with the only copy of your data on it.** Slipway names what would be
  lost, and you decide for each. Before, a rented server was destroyed after 15 minutes,
  whether or not its data had moved.
- **Get a deleted database back**, with its data and passwords, as long as its files are on the
  server: under **Create → Database**, or with `slip db left`.
- **A restart in the middle does no harm.** A deploy finishes its health check before the old
  version goes, files that were being restored are not served half done, an interrupted
  password change is settled, and a cron command that has finished does not run again.
- **An upgrade of Slipway survives a power cut.** From this version on, it goes on by itself
  when the server is back, or is taken back whole. `sudo slipd upgrade undo` goes back to the version
  before, with Slipway's own database as it was then. Running the installer again now upgrades the
  same safe way.
- **Alerts arrive.** One that cannot be delivered is tried again for about an hour. A slow channel
  no longer delays the others, or your cron jobs.
- **Cancel a build**, from its page or with `slip builds cancel`. Builds no longer wait for a
  server that is offline, and a late message from your git host no longer brings back an
  older version.
- **Servers stay in touch.** One that was off for up to six months comes back by itself, one you
  removed can join again, and Slipway tells you when a server's clock is wrong.
- **DNS records** that are deleted or changed at Cloudflare are noticed, and deleted ones are made again.

### The dashboard

- **It sends only what you changed.** When two people work on the same app, one no longer undoes
  what the other saved. If both change the same variable, the second is told before saving.
- **What you type stays**, through a deploy and a look at another tab, and leaving the page asks first.
- **It comes back by itself** after Slipway restarts or is updated, and says so while it waits.
- Changing when file storage is backed up no longer removes its domain, and values with several
  lines, such as private keys, survive the raw editor.
- Keys that are shown only once no longer disappear on Escape or a click beside them.
- A new app with a name that is taken is refused, instead of replacing the other one.
- Errors look like errors: Home and Alerts no longer say that all is well when they could not ask.

### Build and run

- **Websites without a container.** A landing page, documentation or a single-page app is
  only files once it is built. Slipway can now serve those itself, so no program of yours
  runs, uses memory or crashes, and a new version replaces the old one in one step. When a
  build finds that an app is only files, its page suggests it. You keep builds, history,
  rollback, previews and domains; there is no console and no private address. Also as `slip run --site` and `site = true` in
  `slipway.toml`. See
  [Websites without a container](https://disdemon.github.io/Slipway/guides/deploying/#websites-without-a-container).
- **Look after a database without a console.** Its **Database** tab has four new things,
  also as `slip db password`, `login`, `upgrade` and `pool`:
  - **Change password** sets a new one in the database and in every service that takes it
    from the variables, and tells you which services still have the old one typed in.
  - **Look-only logins** for a colleague or a reporting tool, which see all the data and can
    change nothing.
  - **New version** moves PostgreSQL, MySQL, MariaDB or Redis to a newer major version. You
    practise first: that shows whether it works and how long apps cannot write. The
    old data stays until you delete it, so you can go back.
  - **Connection pool** has many apps and replicas share a few connections to PostgreSQL.

  See [Databases](https://disdemon.github.io/Slipway/guides/databases/#move-to-a-newer-version).
- **Stop the old version before the new one starts.** A deploy normally runs the two side
  by side for a moment, so nobody notices it. A chat bot would answer everything twice then.
  Turn the new setting on for such an app under Settings → Deploying, with
  `slip run --stop-first`, or with `stop_first = true` in `slipway.toml`. The app is down
  until the new version is up, and the old one starts again if the new one fails. Compose
  files that say `order: stop-first` and apps moved in from Dokploy with that order get it
  too. A server whose agent is not upgraded yet refuses such a deploy and says so.

### See what is going on

- **See what a slow request waited for.** Slipway can follow a request through all your apps
  and show every query and every call with how long it took. A sentence at the top says what
  stands out, such as the same query 24 times or the call where a failure began. Turn it on
  in a project's new **Traces** tab: apps in Node.js, Python, Java and .NET need no change to
  their code, and others can send traces with OpenTelemetry. It is off until you do, stays on
  your servers, and keeps queries without their values. Also as `slip traces`, `trace = true` in
  `slipway.toml`, and for AI tools. See
  [Follow a slow request](https://disdemon.github.io/Slipway/guides/following-requests/).
- **Slipway on your phone.** Install the dashboard from your browser and turn on
  notifications: your phone or computer tells you when an app stops, a deploy fails or a
  fix from the AI waits for your approval, and a tap opens it. Each person chooses for each device, under
  **Settings → Your devices**. The messages are encrypted, so the browser maker's service
  that carries them cannot read them. On a phone the dashboard now has a bar at the bottom,
  within reach of a thumb. See
  [Slipway on your phone](https://disdemon.github.io/Slipway/guides/on-your-phone/).
- **Your alert channels tell you when a new version of Slipway is out**, by email, Slack,
  Discord, Telegram or any other you set up, and whether it fixes a security problem. One
  message for each version. Before, only the dashboard said so. A channel that gets only
  some rules needs **New version of Slipway** added to them. See
  [Upgrades](https://disdemon.github.io/Slipway/operations/upgrades/).

### AI

- **The AI can fix your code.** When a diagnosis finds the cause in your app's code, choose
  **Write the fix**. Claude reads the repository and writes the change, you read it in the
  dashboard, and approving it opens a pull request. Slipway does not run the code; if
  you have tests that run on pull requests, they do. Nothing is pushed before you approve,
  and nothing is deployed until you merge. It works with GitHub, GitLab, Gitea, Forgejo and
  Bitbucket. An existing GitHub App needs one more permission first: the dashboard says
  which, with a link. Also as `slip ai fix`. See
  [Fixes of your code](https://disdemon.github.io/Slipway/guides/ai/#fixes-of-your-code).

### Marketplace

- **The Marketplace gets new versions of apps between releases of Slipway.** Before, you
  had to upgrade Slipway to get them. When a new version of an app that Slipway tests
  passes its test, it is signed and published, and your Slipway checks the signature.
  Community apps are tried with newer versions every week, and the Marketplace moves to
  those that start. Apps you already run never change by themselves: you are offered the
  update. Without internet access you keep the versions that came with your Slipway. See
  [Where new versions come from](https://disdemon.github.io/Slipway/guides/templates/#where-new-versions-come-from).
- Newer versions of Metabase and n8n. Apps you already installed are not changed until you
  update them.

### Fixed

- **Database backups over 5 GiB.** A large database's backup failed at the end of its
  upload, because storage takes at most 5 GiB in one go, and the nightly base backup of
  point-in-time recovery did too. Backups over 1 GiB now go up in parts, and a dropped
  connection only costs the part it was sending. Upgrade the server the database runs on as
  well as Slipway itself. If your bucket's key is limited to certain actions, allow
  `s3:AbortMultipartUpload` and `s3:ListBucketMultipartUploads` too, so that Slipway can
  clean up after an upload that was cut off.
- A "Backup failed" message about a database led to an empty page. It now opens the
  database's own tab.
- Moving in from Dokploy or Coolify: two apps that name each other in their variables now
  both come along. Before, neither did.

## v0.4.1

This release closes two security gaps we found while preparing for an outside security
test, so we recommend it to everyone. The dashboard is also easier to use without a
mouse, and is now tested in the engines behind Chrome, Firefox and Safari.

### Before you upgrade

Upgrade in **Settings → Updates** or with `slip upgrade latest`. None of your apps and
databases restart, and Slipway's own database does not change. Two things to know:

- **Does an app use your cloud account without a key or password that you gave it?** It
  then signs in as the server it runs on: Amazon calls that an instance role, Google a
  service account, Azure a managed identity. That stops working, unless you allow it on
  that server before you upgrade: see
  [Security](https://disdemon.github.io/Slipway/operations/security/). Apps with keys
  that you entered yourself are not affected.
- **Upgrade when nothing is being deployed.** The image registry of a build server is
  replaced, which takes a few seconds. A deployment that needs it just then can fail;
  start it again.

### Security

- **Apps can no longer ask the cloud about the server they run on.** On some clouds, such
  as Amazon's, a server can fetch keys to your cloud account from a special address
  (`169.254.169.254`), and so could an app that was broken into. Apps and builds are now
  refused there. This does not cover a server that is not in Slipway's private network,
  or containers that Slipway did not start.
- **A server that was broken into can no longer swap the images your other servers run.**
  Only the server that builds your apps can change the images it keeps. The others can
  only download them.

### Dashboard

- **Each browser tab says what is open in it**, such as `web · storefront`, or
  `worker: Keeps crashing · storefront` when an app needs you, with the number of unread
  messages in front.
- **It works better with a keyboard or a screen reader.** The menu of each app on the
  project's map and each line of the audit log can be reached without a mouse, every page
  has a heading, links in a sentence are underlined, and the green and amber of the light
  theme are easier to read.
- **Every change to it is now tested in the engines behind Chrome, Firefox and Safari**,
  and for keyboards and screen readers.

### Marketplace

- Newer versions of Ghost, Gitea, Metabase, n8n, NocoDB, PocketBase and Uptime Kuma. Apps
  you already installed are not changed until you update them. Gitea goes from 28 to 29:
  back it up first, and read its own release notes.

## v0.4.0

This release is about trusting Slipway with your apps: moving them in from the
platform you use now, a database that survives a lost server, image scanning, and
an app page that starts with how the app is doing.

New here? Click around in the
[live demo](https://disdemon.github.io/Slipway/demo/), the real dashboard on
made-up apps, or [install it](https://disdemon.github.io/Slipway/start/install/).

### Before you upgrade

Upgrade in **Settings → Updates** or with `slip upgrade latest`. Slipway upgrades
itself and then your servers, a few at a time. If an upgrade fails, it is undone by
itself. If it succeeds, **you cannot go back to v0.3.0**, because Slipway's own
database has changed; your apps' databases are not touched. The upgrade restarts
none of your apps and databases.

This works differently afterwards:

- **An app opens on its new Overview**, not on its deployments. Those are one tab
  further.
- **Claude Opus 5.6 is the model for new AI set-ups.** If you already chose a model, it
  stays. Change it in **Settings → AI**. An Anthropic account with zero data retention
  may have to stay on Opus 5.5.

Image scanning, a second copy of a database, secrets from Infisical and AI tools that
sign in are all off until you turn them on.

These have passed our tests but not yet much real use: moving in from a live server,
sign-in from each AI tool, Infisical, and a second copy on servers far apart.
[Tell us](https://github.com/Disdemon/Slipway/issues) what goes wrong.

### Move in

- **Move in from Dokploy or Coolify.** Slipway reads the server you use now and
  recreates its projects, apps, databases, variables, domains and schedules. The old
  server keeps running until you point your domains here. Files in volumes stay
  behind. See [the guide](https://disdemon.github.io/Slipway/guides/moving-in/).
- **Copy a database from another server** into one of yours, in its **Database** tab.
  Works for PostgreSQL, MySQL, MariaDB, MongoDB and Redis.
- **A domain gets its certificate within minutes of pointing here**, however long it
  was set up before. It could take up to six hours.

### See how it is doing

- **An app opens on how it is doing**: its requests, failures, speed and memory of the
  last day, where it is, what it works with, and its last versions. When it is broken,
  the page starts with the way out: the proposed fix, the version to go back to, and
  what the app said last.
- **The project map shows the last hour** of every service on its card, and uses large
  screens better.
- **A project's top bar fits narrow windows and tablets.** Create could end up off the
  screen. A preview's banner no longer covers its apps on the map.

### Safer

- **A Postgres database can survive a lost server.** Keep a second copy on another
  server, and it takes over by itself, usually within a minute. It takes three servers;
  the third only votes. Turn it on in a database's **Database** tab. See
  [the guide](https://disdemon.github.io/Slipway/guides/database-failover/).
- **Scan images for known vulnerabilities**, each day and before a new version goes
  live. Choose whether a serious one stops the deployment, and accept those that do not
  matter for your app. Turn it on in **Settings → Image scanning**. See
  [the guide](https://disdemon.github.io/Slipway/guides/image-scanning/).
- **Secrets from Infisical.** Keep your passwords and keys there, and Slipway fetches
  them for an environment. When one changes, the services that use it get it within
  five minutes. Connect it in a project's **Settings → Shared variables**. See
  [the guide](https://disdemon.github.io/Slipway/guides/secret-stores/).

### Build and preview

- **Preview any branch or image**, not only pull requests: a temporary copy of your
  apps at an address of its own. It follows the branch, and goes when the branch does.
- **Previews need no domain** when you have one server: use the free address offered.
- **AI tools sign in with your account**, instead of with a key you paste. Give Claude,
  Cursor or another tool your dashboard's `/mcp` address, and your browser asks what it
  may do and where. See and disconnect your tools in **Settings → AI tools**.
- **A Compose stack can have a `.env` file** of its own, kept as secrets.
- **The Marketplace fills on the first try** more often: a catalogue whose server is
  busy is asked again right away, not an hour later.
- **Newer versions of ten apps** in the Marketplace, such as n8n, Ghost and Metabase.

### Fixed

- MongoDB older than 5.0 in a Compose file runs as written: Slipway's own databases
  need 5.0 or newer.
- A plan by the AI that did not follow its format is asked for once more, instead of
  failing right away.

## v0.3.0

This release is about seeing and finding things: a dashboard you can arrange and
color yourself, databases and logs you can read at a glance, a map that shows what
your apps send each other, and a search box you can ask questions.

New here? Click around in the
[live demo](https://disdemon.github.io/Slipway/demo/), the real dashboard on
made-up apps, or [install it](https://disdemon.github.io/Slipway/start/install/).

### Before you upgrade

Upgrade in **Settings → Updates** or with `slip upgrade latest`. Slipway upgrades
itself and then your servers, a few at a time. If an upgrade fails, it is undone by
itself. If it succeeds, **you cannot go back to v0.2.0**, because Slipway's own
database has changed; your apps' databases are not touched. The upgrade restarts
none of your apps and databases.

This works differently afterwards:

- **An app opens beside the map**, not over it. Drag its edge to make it wider, or
  open it as a full page.
- **Times follow your browser's clock everywhere.** Logs used 24 hours whatever the
  rest did. Choose 24-hour or AM/PM yourself in **Settings → Appearance**.
- **Each server counts how much your apps send each other** over their private
  network. It never reads what they say. Servers with a Linux older than 5.7 count
  nothing; everything else works there as before.
- **Uptime of 100% now means never down**, and a check younger than 30 days says how
  many days its number covers.

Charts of 30 days, and what apps send each other, start filling up from the
upgrade on. A server that was off during the upgrade keeps working on the old
version. Upgrade it in **Settings → Updates** when it is back.

The search box's answers have passed our tests but are hardly used with a real key
yet. [Tell us](https://github.com/Disdemon/Slipway/issues) what goes wrong.

### Make it yours

- **Themes**: eight looks, each dark and light, with an accent color of your own,
  text size, spacing and a clock. They follow your account to every browser.
- **Arrange Home**: move, size and take off its panels, and add cards and charts of
  your apps, projects and servers. Charts have a pin that puts them there. An Admin
  can set the order the team starts with.
- **Your own name and logo** on the dashboard, its sign-in page and the browser's
  tab, and a theme that new members start with. An Admin sets them.
- **A project as a map, cards or a list** you can sort. Pin, color and drag your
  projects in the sidebar.

### See more

- The dashboard uses the whole window, however wide.
- **Everything**, a new page: the apps, domains, deployments and backups of all
  your projects, by status, project and environment. Save a filter to come back to
  it. It says which apps with data are not backed up.
- **A database opens on an overview**: its size, connections and how much it reads
  from memory, its last backup and last tested restore, where to reach it, what
  runs now, its slowest queries and its largest tables. New PostgreSQL databases
  count their queries from the start; for one you have, turn it on there, which
  restarts it.
- **Logs you can read**: fields of JSON and logfmt lines become columns, and each
  app has its own color where their lines are together. Bars show when there were
  many lines, warnings and errors: click or drag over them to see that moment.
  Search for errors alone, send a search to somebody by its address, or pin it to
  Home. `slip logs --level error` does it in a terminal.
- **The map shows what your apps send each other**, with the amount on the line, and
  an app's **Metrics** tab lists who it talks to. Nothing to add to your apps.
- Charts reach back 30 days instead of 7. They are calmer, and those beside each
  other line up.

### Do more from where you are

- **Ask in the search box.** Type "why is checkout slow" and Claude, with your own
  API key, looks at the logs, charts, deployments and databases and answers there.
  Type "give the worker more memory" and the change waits in the review, like one
  you made yourself. It sees what you may see, with secrets taken out, and nothing
  it prepares runs without a yes.
- **Home has the buttons for what needs you**: restart an app, open its logs, or
  read and approve a proposed fix.
- **Select several apps** to deploy, restart, delete or put on Home together.
- Deploys are called by their commit message or by what was changed, no longer
  "Deploy #19".
- AI agents over MCP can look at the servers, at what apps send each other and at
  how a database is doing.

### Fixed

- A project created right after another one was deleted could leave its server
  stuck: the new apps did not start, and new domains on that server were not
  applied. A server that is stuck this way recovers with the upgrade.
- When GitHub or another git host is too busy to answer, or the connection breaks,
  Slipway tries twice more before it says that a branch or a file cannot be read.

## v0.2.0

Slipway runs your apps and databases on servers you own. This release brings a
new dashboard, a marketplace of about 690 ready-made apps, and apps that recover
by themselves.

New here? Click around in the
[live demo](https://disdemon.github.io/Slipway/demo/), the real dashboard on
made-up apps, or [install it](https://disdemon.github.io/Slipway/start/install/).

### Before you upgrade

Upgrade in **Settings → Updates** or with `slip upgrade latest`. Slipway upgrades
itself and then your servers, a few at a time. If an upgrade fails, it is undone by
itself. If it succeeds, **you cannot go back to v0.1.1**, because Slipway's own
database has changed; your apps' databases are not touched. You need not do
anything first, but this is a good moment to turn on the backup of Slipway itself,
under **Settings → Backups**.

The upgrade restarts none of your apps and databases. The websites on each server,
and the dashboard, are away once for a moment, while Caddy, the web server in front
of your apps, is replaced: half a second in our test, which upgrades a v0.1.1 with
apps, databases and a second server on it.

**Check copies of environments and previews you made before.** They may still use
the database of the environment they were copied from, and the upgrade does not
change that. Look at their variables: in a copy named `staging`,
`db.shop.internal` should be `db.staging.shop.internal`. Change it, or delete the
copy and make it again after the upgrade.

This works differently afterwards:

- **Saving in the dashboard no longer deploys at once.** Settings and variables
  wait until you press **Review and deploy**. Pushes to git, `slip` and the API
  deploy as before. You can switch this off for each environment in the project's
  settings.
- **An app that does not answer for a minute is restarted**, if it has a domain or
  a health check path. One that crashes again and again is tried every 5 minutes.
  This starts as soon as its server is upgraded. If an app is often busy for that
  long, clear **Recover it when it goes wrong** in its settings. Databases are
  always left alone.
- **Volume backups are encrypted from now on**, each app's with a password that
  Slipway keeps. If you lose Slipway's server and have no copy of the password, the
  backups cannot be opened. So turn on the backup of Slipway itself, or copy the
  password from the app's **More → Backups**. The first new backup sends everything
  again. Older backups stay and can still be restored.
- **Three limits reach each app at its next deploy.** Some memory is kept for the
  system and Slipway: a tenth of the server's, at least 256 MiB and at most 2 GiB.
  An app can have 4096 processes. Docker keeps the last 30 MB of its output.
- **You may get new alerts.** Channels that get every alert now also hear of an
  app that ran out of memory, stopped answering or fails more than 10% of its
  requests, and of failed builds.
- **Compose files**: a service set to 0 replicas is no longer started. Before, one
  copy ran. A service with `depends_on` conditions now waits for them.
- **The server of an app that keeps files**: you can no longer just pin the app to
  another one, as it started there with empty folders. Use **Move**, which takes
  the files along.

A server that was off during the upgrade keeps working on the old version. Upgrade
it in **Settings → Updates** when it is back: most of what is new needs that.

Some parts have passed our tests but are hardly used on real servers yet: file
storage, automatic scaling, the Cloudflare tunnel and the new volume backups. Your
backups change over by themselves, so download the first new one and see that your
files are in it. [Tell us](https://github.com/Disdemon/Slipway/issues) what breaks.

### The dashboard

- A new look: black and dark gray, or white, with teal only for what you can
  click. It opens faster, works on a phone, and can go on its home screen.
- **Home** says whether all is well or what needs attention, with your projects,
  servers and the latest activity.
- **The map** of a project is live: what each build is doing, how many visitors
  each app has, and what is wrong. Move, zoom and tidy it, and right-click an app
  for its logs, data or shell.
- **Create** is one search box: your repositories, every public repository on
  GitHub, databases, ready-made apps and Docker images. Press `C` to open it.
- **Deploy a repository with its address alone.** Slipway looks at it first and
  fills in the port, the variables, the database it asks for and a working
  address.
- **Review changes** shows each one, old and new, and which apps restart, then
  deploys them all at once.
- **Inbox** shows what happened while you were away.
- An app's page has one list of deployments, each with its build log and what it
  changed.
- **Traffic**: requests, failures, response times and the busiest pages, for an
  app or a whole project. **Logs** and **Metrics** of a whole project in one
  place.
- Variables, SQL, config files and Compose files have an editor with line
  numbers, undo and find.

### Marketplace

- About 690 ready-made apps, up from about 200, with a page for each that shows
  what it runs and what it keeps. Among them are Supabase, Penpot, Twenty,
  Chatwoot, Authentik, Odoo, Dify and ERPNext.
- Slipway deploys 20 of them every week to check that they work. From 26 December
  on, a test server also starts each of the others once a week, and the
  Marketplace shows which ones did and why one did not.
- **Updates** for apps you deploy from now on: you see every change before it is
  made, and what you changed yourself stays.
- **Your own templates**: save a project and deploy it again in one step.
  Secrets are never saved.
- API keys and passwords you type for an app are kept as secrets. They were plain
  variables before; updating an app moves its keys too.

### Deploy and run

- **Automatic scaling** by CPU, by requests a minute, or both, between the fewest
  and the most replicas you allow.
- **Apps that sleep** when nobody visits and start again for the next visitor.
- **Apps that run once** per deploy, and apps that wait for others.
- **Several apps on one domain**: send a path such as `/api` to another app.
- **Move** an app or a database to another server with its files, or
  **duplicate** one.
- **Private images**: sign in once to GitHub, Docker Hub, GitLab or a registry of
  your own.
- **Deploy links** for other tools to call, and **Get the newest version** for an
  image such as `app:latest`.
- **Shared variables** for all apps of an environment, and **copying changes**
  from staging to production. Values of secrets are never copied.
- Reserve memory and CPU, and see what an app uses beside its limits.
- An app's own entrypoint and user, folders shared between apps, and the
  container settings that few apps need. Compose files keep all of these, where
  they gave a warning before.
- Your first app from git makes one of your servers the builder. Before, you had
  to run a command for that.

### Data

- **File storage** for uploads and pictures, S3-compatible, beside the databases.
  An app connects in one click.
- **See and change your data**: tables, filters and SQL for Postgres, MySQL and
  MariaDB. MongoDB and Redis can be browsed.
- **Files** of an app: open, change, upload and download them in the browser.
- **Volume backups** send only what changed, with no size limit and no copy on
  the server's disk. They open with [restic](https://restic.net) too, without
  Slipway.

### Servers

- **A page for each server**: how busy it is, what runs there, and the updates of
  its system on Ubuntu and Debian, which an Admin installs or not.
- **Cloudflare**: apps and logs see the visitor's address, stored files are
  cleared after a deploy, and visitors can come in through a tunnel, so a server
  needs no open ports for them.
- Newer versions of what Slipway runs: Caddy 2.11.9, the image registry 3.1.5,
  BuildKit 0.35.2 and Railpack 0.46.2.

### Alerts and the API

- Alerts also go to Microsoft Teams, Google Chat, Mattermost, Rocket.Chat, ntfy,
  Gotify, Pushover and PagerDuty.
- The dashboard, `slip ps` and the AI diagnosis say why an app went down.
- **[API reference](https://disdemon.github.io/Slipway/api/)**:
  everything the dashboard does, you can do from a script. Your own Slipway has
  it as an OpenAPI file at `/api/v1/openapi.json`.

### Fixed

- In the dashboard, an app created with the name of one that exists replaced that
  one. It now asks for another name.
- New copies of an environment, and previews, no longer reach the database and apps
  of the original. Those you made before need a look (see above).
- A Slipway update with a new version of Caddy took a server's websites down
  while it was downloaded, and for good if that failed.
- A Postgres database with version `18-alpine` stopped as soon as it started, and
  one could be changed from `17-alpine` to `18-alpine`, which its data does not
  survive. That change is now refused.
- A new MongoDB database could, rarely, never take a write until it was
  restarted.
- A cron job that failed could go on showing as running.
- Some community apps were deployed only in part.
- A project's settings page was blank in the newest browsers.

## v0.1.1

Run an app from the dashboard without needing `slip` or a file: its storage,
domains, config files and limits are all there now.

Config files need the new agent: upgrade your servers after the dashboard. A
server that has not been upgraded refuses to deploy an app that has some, and
says so.

### New

- Keep folders of an app, open server ports, and set its health check, start
  command, and memory and CPU limits in the dashboard.
- Add, change and remove a service's domains in the dashboard, and change the
  image it runs.
- Config files: text files written into an app's container before it starts,
  from the dashboard, `slip run --file` or `files` in `slipway.toml`.
- Compose files from git bring the text files they mount, and `configs`, along
  as config files.
- A free address for services without a domain of their own, through sslip.io.
- Add a server from the dashboard: it gives you the command to run.
- The dashboard shows what to do first, and the setup page says where to find
  the setup code.
- The installer names the program or container that has port 80 or 443, and
  `--address IP` installs Slipway on one of the server's addresses only.
- Newer versions of the apps in several templates.

### Fixed

- DNS records through Cloudflare are now made for the server slipd itself runs
  on, when it has a public IPv4 address.
- Names and addresses fit on phones, and inputs with a set width, such as the
  pre-deploy command's, are drawn at the right size.
- A folder of a private repository, named where a file belongs, is no longer
  read as if its listing were the file.

## v0.1.0

The first release of Slipway: deploy apps, databases and preview environments
to servers you own.

Slipway is before 1.0. Things may still change between releases, and only the
latest release gets fixes.

### Deploy

- From a git push, a Dockerfile, Railpack or an image; Docker Compose files;
  `slipway.toml`, with `slip up` and `slip eject`.
- 20 one-click templates, and community catalogues.
- Health-gated deploys with rollback, pre-deploy commands, build variables and
  secrets, watch paths.
- GitHub, GitLab, Gitea, Forgejo and Bitbucket.
- Wait for CI, opt-in per service: a pushed commit is built and deployed only
  once every status and check the git host reports on it has succeeded.
  Manual deploys, rollbacks and redeploys do not wait.
- Replicas across servers, cron jobs, a shell into any container. A cron run
  waits while its service's latest deploy runs a pre-deploy command, then
  starts on the new image, or on the serving one if the command fails or takes
  too long.

### Environments and data

- Projects with environments and a preview per pull request.
- Variables, references and secrets, sealed in the database.
- Domains with automatic HTTPS, wildcard certificates.
- Redirects, basic auth and response headers for each domain, and a maintenance
  page you can switch on for a service.
- Postgres, MySQL, MariaDB, MongoDB and Redis, with S3 backups, restore
  drills and Postgres point-in-time recovery; volume backups.

### Operate

- Live and stored logs, request logs and drains; metrics; alerts to Discord,
  Slack, Telegram, email and webhooks.
- Built-in alert rules, CPU use among them, with thresholds and durations you
  can change for everyone; a project can override those of its services.
- Uptime checks and status pages; a project timeline.
- Self-upgrade that rolls back; control-plane backup and restore.

### Servers and teams

- A WireGuard mesh, a registry on each builder, image cleanup.
- Servers at Hetzner and DigitalOcean, DNS records at Cloudflare.
- Roles and project limits, single sign-on, passkeys, two-factor sign-in, a
  hash-chained audit log.
- AI diagnosis, reversible AI actions with approvals, and an MCP server.

### Security

- Releases are signed keylessly and come with SBOMs. The installer and
  self-upgrade check the signature before installing anything:
  [Verifying releases](https://disdemon.github.io/Slipway/operations/verifying-releases/).
- A [security policy](SECURITY.md) with private vulnerability reporting.

### Install

On a fresh Ubuntu 22.04 or 24.04, or Debian 12 server:

```sh
curl -fsSL https://raw.githubusercontent.com/Disdemon/Slipway/main/deploy/install.sh | sudo sh -s -- --domain slip.example.com --email you@example.com
```

See [Install](https://disdemon.github.io/Slipway/start/install/).

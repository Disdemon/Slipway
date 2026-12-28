---
title: Move in from Dokploy or Coolify
description: Recreate the projects, apps, variables and domains of a Dokploy or Coolify server in Slipway, while the old server keeps running.
sidebar: { order: 0 }
---

Slipway can read the server you use now and recreate what is on it. It only reads: nothing changes there, and your visitors stay on the old server until you change your domains.

You need a Slipway server that is ready. A second machine is best: on the old one, the two would want the same ports. If you build from private repositories, [connect your Git host](/guides/git-providers/) first. You have to be an Admin.

## 1. Make a key on the old server

- **Dokploy:** make an API key in its settings, as an owner or admin, with **Full access**. With less, Dokploy hides the passwords and Slipway stops.
- **Coolify:** turn on **API access** in its settings. Then make an API token that may `read` and `read:sensitive`, as an admin of the team. A token reads one team, so repeat this for each.

Delete the key when you are done. Slipway uses it once and does not keep it.

## 2. Read the server

In Slipway, press **New project** and then **Move them in**. The search box finds it too, as *Move in*. Choose the platform, give its address and the key, and press **Read the server**.

You see every project with its apps, databases and Compose files. Under each one is what will be different here. Untick what should stay, and change the names of the projects if you like.

## 3. Recreate it

Press **Recreate here**. Slipway makes the databases first, then the apps, then the Compose files, and starts them right away with the variables they have. Leave out what must not run in two places at once, such as an app that sends mail by itself, and bring it over when you switch. Something that fails says why. Fix that and press **Try the rest again**: what is there already stays as it is.

| Comes along | Stays behind |
|---|---|
| Projects and environments | Files in volumes |
| Apps from Git and from images, with their build settings | Folders of the server that an app used |
| Variables, shared variables and secrets | Backups and their settings |
| Databases, with their users and passwords | The data in them, until you [copy it](#4-copy-the-databases) |
| Compose files, with their `.env` | Deploy history, logs and members |
| Domains, with their paths and passwords | Certificates: Slipway gets its own |
| Scheduled commands, turned off | |

Variables that named another app or database there now name the one here. If a password of a database is in them, it becomes a [reference](/guides/environments-and-variables/), so it stays right when you change it.

Dokploy and Coolify build with Nixpacks when there is no Dockerfile, and Slipway with Railpack. The start and build commands come along, but look at the first build of those apps.

## 4. Copy the databases

Press **Copy data** beside a database. Slipway fetches everything with the database's own tools.

For that, the old database has to be open to other servers for a moment:

- **Dokploy:** open the database and set a port under **Public access**.
- **Coolify:** open the database, and under **Public access** set a public port and make the access public.
- **A database inside a Compose file:** give it a port in that file on the old server, such as `ports: ["15432:5432"]`, and deploy it again. It has its own **Copy data**, under the app it belongs to.

Close it again after the last copy. In the old server's firewall, let only the Slipway server through: some of these databases do not encrypt the connection. Docker's ports go around `ufw`, so use the firewall of your hosting company.

You can copy as often as you like. Each copy replaces what the one before it brought. The same button is in each database's **Database** tab, under **Copy from another server**, for this and any other database.

The old server's backups did not come along: choose a schedule in the same tab.

## 5. Bring the files over

Files in volumes are not copied, so an app that keeps uploads or settings in files starts without them. Download them from the old server, for example with `scp` or the file manager of your hosting company, and upload them in the app's [**Files** tab](/guides/cron-and-shell/). A file that changes until the last moment has to come over again when you switch.

## 6. Try it

An app with a domain also gets a temporary address, with **Try it** beside it. Your own domains are set up in Slipway already, but they still lead to the old server. If Slipway [keeps your DNS records at Cloudflare](/guides/domains-and-https/), it leaves the ones that are there alone. A domain that has no record of its own and works through a wildcard is left out, with a note: add it when you switch.

## 7. Switch

1. Stop the apps on the old server that write to its databases, so that nothing is lost.
2. Copy each database once more, and bring over the files that changed. Do not do this again later: it would replace what is new here.
3. Point the domains at the address the page shows. Once a domain leads here, it gets a check mark.
4. Turn on the scheduled commands in each app's **Cron jobs** tab.

If something is wrong, point the domain back and start the old app again. What people saved here in the meantime stays here, so decide soon. Before you turn the old server off, check that nothing you still need runs only there.

## If it does not work

- **It cannot read a repository.** Connect the Git host under **Settings → Git**, then try the rest again.
- **An app cannot find another one.** Look at its variables for the name of a container on the old server, and use a [reference](/guides/environments-and-variables/) instead.
- **The copy says the old database could not be read.** Check that its port is open, and that a firewall lets the Slipway server in. A domain behind Cloudflare does not lead to a database: use the server's IP address.
- **A domain has no certificate after the switch.** It comes within a few minutes of the change. Through Cloudflare's proxy, Slipway cannot see the change and may take hours: remove the domain from the app and add it again, which asks at once.
- **A Compose file is in a project of its own.** One of its services has a name that is taken in the project it belongs to, and its services find each other by these names.

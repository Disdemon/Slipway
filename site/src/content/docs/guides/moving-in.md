---
title: Move in from Railway, Dokploy or Coolify
description: Recreate the projects, apps, variables and domains you have at Railway or on a Dokploy or Coolify server in Slipway, while everything keeps running there.
sidebar: { order: 0 }
---

Slipway can read what you use now and recreate it on your own server. It only reads: nothing changes there, and your visitors stay where they are until you change your domains.

You need a Slipway server that is ready. Coming from Dokploy or Coolify, a second machine is best: on the old one, the two would want the same ports. If you build from private repositories, [connect your Git host](/guides/git-providers/) first. You have to be an Admin.

## 1. Make a key

- **Railway:** make a token on [the Tokens page](https://railway.com/account/tokens) of your account. With **No workspace** Slipway sees all your projects, with a workspace only the projects of that one. A project token is not enough.
- **Dokploy:** make an API key in its settings, as an owner or admin, with **Full access**. With less, Dokploy hides the passwords and Slipway stops.
- **Coolify:** turn on **API access** in its settings. Then make an API token that may `read` and `read:sensitive`, as an admin of the team. A token reads one team, so repeat this for each.

Delete the key when you are done. Slipway uses it once and does not keep it.

## 2. Read what is there

In Slipway, press **New project** and then **Move them in**. The search box finds it too, as *Move in*. Choose the platform and give the key, with the address of the server for Dokploy and Coolify. Then press **Read the server**, or **Read my projects** for Railway.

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

An app that was built with Nixpacks is built with Railpack here. The start and build commands come along, but look at the first build of those apps.

### From Railway

- **Sealed variables stay behind.** Railway shows their values to nobody. Slipway lists them beside each app: type them in, in the app's **Variables** tab. An app may not start until you do.
- **An app that runs on a schedule** becomes an app that does nothing by itself, with a cron job that runs its command. The job is turned off until you switch.
- **References** between services and to shared variables keep working. One to a public address keeps the address at Railway, with a note, so you can change it.
- **A database on several servers** becomes one database. Give it a [second copy](/guides/databases/) here once its data has arrived.
- **PostgreSQL extensions** that are not part of PostgreSQL itself, such as pgvector and PostGIS, are not in Slipway's databases. Copying a database that uses one fails and changes nothing. Run such a database from an image that has the extension.
- **Storage buckets, functions and uploaded code** do not come along. An app that uses a bucket keeps using the one at Railway, so while you try, an upload or a delete changes the real files. [Move the bucket](#storage-buckets) before you close anything there.
- **Settings in a `railway.json` or `railway.toml`** may be missing: compare the app's settings here with that file. Slipway does not read the file itself.
- **Variables that start with `RAILWAY_`** do not exist here. If your code reads one, set it by hand or use [Slipway's own](/guides/environments-and-variables/).
- **Regions** do not come along. Where an app runs is up to your servers.

## 4. Copy the databases

Press **Copy data** beside a database. Slipway fetches everything with the database's own tools.

For that, the old database has to be open to other servers for a moment:

- **Railway:** open the database's settings and add **Public Access** under **Networking**. If it was there when Slipway read it, the address and port are filled in already. Railway charges for the data that leaves.
- **Dokploy:** open the database and set a port under **Public access**.
- **Coolify:** open the database, and under **Public access** set a public port and make the access public.
- **A database inside a Compose file:** give it a port in that file on the old server, such as `ports: ["15432:5432"]`, and deploy it again. It has its own **Copy data**, under the app it belongs to.

Close it again after the last copy. In the old server's firewall, let only the Slipway server through: some of these databases do not encrypt the connection. Docker's ports go around `ufw`, so use the firewall of your hosting company.

You can copy as often as you like. Each copy replaces what the one before it brought. The same button is in each database's **Database** tab, under **Copy from another server**, for this and any other database.

The old server's backups did not come along: choose a schedule in the same tab.

## 5. Bring the files over

Files in volumes are not copied, so an app that keeps uploads or settings in files starts without them. A file that changes until the last moment has to come over again when you switch.

1. Download them to your computer. From a server, use `scp` or the file manager of your hosting company. From Railway, use its [command line tool](https://docs.railway.com/cli/volume), linked to the project:

   ```sh
   railway volume files download / ./files
   ```

2. Pack them into one file, as folders cannot be uploaded:

   ```sh
   tar -czf files.tar.gz -C files .
   ```

3. In the app's [**Files** tab](/guides/cron-and-shell/), open the folder of the volume and upload `files.tar.gz`, up to 256 MiB.
4. In the app's **Shell** tab, unpack it there. For a volume at `/data`:

   ```sh
   cd /data && tar -xzf files.tar.gz && rm files.tar.gz
   ```

Then look in the **Files** tab whether everything is there, before you close the old place.

### Storage buckets

1. Create [file storage](/guides/file-storage/) here, and give it a domain in its **Domains** tab for as long as you copy.
2. Copy the files with a tool that speaks S3, such as [rclone](https://rclone.org/s3/). Set up both sides in it: the bucket at Railway with what its **Credentials** tab shows, and the new one with its domain, its keys and path-style addresses on.

   ```sh
   rclone copy railway:OLD-BUCKET slipway:files
   ```

3. In each app that uses the bucket, [connect the new storage](/guides/file-storage/#connect-an-app), and change the app's own variables for the address, the keys and the bucket's name.
4. When you switch, run the same command once more for the files that are new.

## 6. Try it

What you try here has your real keys and variables: a test order can charge a real card and mail a real customer. Put test keys in while you try, where a service has them, and the real ones back before you switch.

An app that visitors reach also gets a temporary address, with **Try it** beside it. Your own domains are set up in Slipway already, but they still lead to the old place. An address that belongs to the platform, such as one that ends in `up.railway.app`, stays there. If Slipway [keeps your DNS records at Cloudflare](/guides/domains-and-https/), it leaves the ones that are there alone. A domain that has no record of its own and works through a wildcard is left out, with a note: add it when you switch.

## 7. Switch

1. Stop the apps in the old place that write to its databases, so that nothing is lost. They are offline from now until step 3 has taken effect, so pick a quiet hour.
2. Copy each database once more, and bring over the files that changed. Do not do this again later: it would replace what is new here.
3. Point the domains at the address the page shows, where you manage them. A domain that leads to Railway usually has a CNAME record: delete that and add an A record. Once a domain leads here, it gets a check mark.
4. Turn off every schedule in the old place, also of apps that save nothing. Then turn on the cron jobs in each app's **Cron jobs** tab.

If something is wrong, point the domain back and start the old app again. What people saved here in the meantime stays here, so decide soon. Before you turn the old one off, check that nothing you still need runs only there.

## If it does not work

- **It cannot read a repository.** Connect the Git host under **Settings → Git**, then try the rest again.
- **An app cannot find another one.** Look at its variables for the name of a container on the old server, and use a [reference](/guides/environments-and-variables/) instead.
- **Railway allows no more requests.** It counts them by the hour, and its cheapest plans allow the fewest. Try again an hour later, or with a token of one workspace.
- **The copy says the old database could not be read.** Check that its port is open, and that a firewall lets the Slipway server in. A domain behind Cloudflare does not lead to a database: use the server's IP address.
- **A domain has no certificate after the switch.** It comes within a few minutes of the change. Through Cloudflare's proxy, Slipway cannot see the change and may take hours: remove the domain from the app and add it again, which asks at once.
- **A Compose file is in a project of its own.** One of its services has a name that is taken in the project it belongs to, and its services find each other by these names.

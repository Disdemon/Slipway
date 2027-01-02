---
title: Move in from Railway, Dokploy or Coolify
description: Recreate the projects, apps, variables and domains you have at Railway or on a Dokploy or Coolify server in DokForge, while everything keeps running there.
sidebar: { order: 0 }
---

DokForge can read what you use now and recreate it on your own server. It only reads: nothing changes there, and your visitors stay where they are until you change your domains.

You need a DokForge server that is ready. Coming from Dokploy or Coolify, that can be [the server you have](#on-the-same-server), or another one. If you build from private repositories, [connect your Git host](/guides/git-providers/) first. You have to be an Admin.

## On the same server

DokForge can run beside Dokploy or Coolify, take over from it, and then remove it. At first their proxy, the program that lets visitors in on ports 80 and 443, stays and hands DokForge its own. So nothing goes offline when you install it. In the end the server has only DokForge.

1. **Look before you start.** Back up what matters in Dokploy or Coolify, to a place outside this server. Old and new apps run at the same time for a while, so the server needs room for both: `free -h` shows the free memory and `df -h` the free disk. With little left, move one app at a time and stop its old one before the next.
2. **Ask whether the server is ready.** This changes nothing. It says what would be in the way, and how to solve it.

   ```sh
   curl -fsSL https://github.com/Disdemon/DokForge/releases/latest/download/install.sh | sudo sh -s -- --check --beside dokploy
   ```

3. **Install DokForge beside it.** Use `--beside coolify` for Coolify. Point the domain for DokForge's dashboard at the server first, or leave out `--domain` to get a free one.

   ```sh
   curl -fsSL https://github.com/Disdemon/DokForge/releases/latest/download/install.sh | sudo sh -s -- --domain dok.example.com --beside dokploy
   ```

4. **Move your apps in.** [Make a key](#1-make-a-key), open **Move in** and choose the one beside DokForge. Then [read it](#2-read-what-is-there) and [recreate](#3-recreate-it) what you want. Visitors still reach the old apps.
5. **Copy the data.** Press **Copy data** beside a database and **Copy files** beside an app. It is copied on the server, and nothing is opened to the internet. The old ones are only read. Then try the apps, at the address under **Try it**.
6. **Move one app over after the other.** Turn off **Auto Deploy** of the old app in Dokploy or Coolify, or a push starts it again. Then press **Move over** beside its domain, in a quiet moment. DokForge stops the old app, copies its data once more, starts the new one with it, and has its visitors come here. Your DNS stays as it is. The app is away for about as long as one copy and one start take. [What happens then](#moving-an-app-over) is below.
7. **Look at it.** **Go back** undoes the move. Turn on the cron jobs in the app's **Cron jobs** tab, if you did not let the move do it.
8. **Let DokForge take the ports.** When everything has moved, open the server's page and press **Take over ports 80 and 443**. The old proxy stops, and DokForge goes on with its certificates. All sites are away for a few seconds. If it does not work, the old proxy gets the ports back.
9. **Turn the old platform off.** The same page lists what is only there, and whose data was never copied. Press **Turn Dokploy off**. All of it stops, which frees its memory, and nothing is deleted. Its scheduled backups stop as well. DokForge names the databases and apps that have no [backups here](/guides/databases/) yet. **Turn it on again** undoes it.
10. **Delete it.** Wait about a week, so that a weekly job or a worker without a domain is missed in time. Then press **Delete Dokploy** and choose which of its data goes too. What you copied is ticked, and what you did not copy stays unless you tick it. This cannot be undone. Coolify signed in to its own server with an SSH key. DokForge leaves it and names it: delete the line that ends in `coolify` from `/root/.ssh/authorized_keys`, as Coolify's copies of that key may still be in a backup.

### Moving an app over

Apps that use the same database, or each other, move together with it. DokForge sees that in their variables, config files, commands, domains and Compose files, and names them all before it begins. It also names databases that no app seems to use. If one that belongs there is missing, its address is somewhere DokForge does not look. Choose the database under **Wait for other apps** in that app's settings, and they move together.

1. If its data was never copied, it is copied first and tried here, while the old app runs.
2. The old apps stop, but not their databases. **From here on visitors meet an error.** DokForge looks whether they really do: if something else there still answers, it stops the move and says so.
3. The data is copied once more, and replaces what is here. What you saved while trying is gone.
4. The apps here start with it.
5. Their domains come here, and DokForge looks whether they answer as well as before.
6. The server confirms that the old apps stay stopped. Only then is it done.

An app that saves nothing is switched first and stopped after, so its visitors notice nothing.

**If anything fails, the old apps start again by themselves** and keep their domains, and DokForge says why. That is also so if you press **Stop**, or if DokForge restarts in the middle. Even a server that loses its connection to DokForge starts them again after ten minutes.

**An app that keeps files outside its volumes is not stopped.** Dokploy deletes the container of a stopped app, and with it an SQLite file inside it or a folder that the image asked a volume for and Dokploy has none for. DokForge names them instead of losing them. Copy what you need, and switch that app [by hand](#by-hand).

**Go back** works after the move too, until DokForge has the ports. What people saved here in the meantime stays here, and the old app will not have it. Once people use the new app, do not copy again: that replaces what they saved.

Dokploy's daily clean-up deletes what belongs to stopped apps. DokForge keeps the images and volumes of those it stopped from it, until you delete Dokploy.

### By hand

Open **Switch single domains yourself** on the server's page to have only a domain come here. That stops nothing and copies nothing, so do it in this order:

1. Stop the old app in Dokploy or Coolify, but leave its database running. With a Compose file they stop the database as well, and then it cannot be copied. Stop only the app instead, on the server: find its container with `docker ps` and use `docker stop NAME`.
2. Press **Copy again** beside its data.
3. Press **Switch here**. Do this at once for all apps that use the same database, or they write to two different ones.
4. Turn off the app's schedules there, then turn on its cron jobs here.

**Switch back** sends the visitors to the old app again. Start that first.

### Good to know

- DokForge writes one file on the other side, `dokforge.yml` in the folder of its proxy. Until you let it take the ports it changes nothing else, and stops only what you move over.
- Until then the old proxy also gets the certificates, and its limits count. By default it breaks off uploads that take longer than a minute.
- Once DokForge has the ports, domains that are only at the old platform answer nobody, also the one of its dashboard. The page lists them before. Open Dokploy at port 3000 of the server's IP address then, and Coolify at port 8000. Look before whether that works, as a firewall may be in the way. **Give the ports back** undoes it. If DokForge's dashboard itself does not come back, run `sudo dok-agent ports back` on the server.
- DokForge sends every visitor to HTTPS. If a domain had none before and is behind Cloudflare, set the SSL mode there to **Full** before DokForge takes the ports. With **Flexible**, its visitors go round in circles.
- Coolify has to use Traefik as its proxy, which is what it installs. With Caddy it does not work.
- While a database is copied, an app here that has it open in the middle of something is signed out of it after five seconds, as it would hold up the copy. It signs in again by itself.
- With **Randomize** on, Dokploy adds letters to the names of a Compose file's services. Here they have the names in the file. If a variable names a service with those letters, change it.
- A database that an app runs by itself, from an image DokForge has no databases for, is copied as files. **Move over** stops it first. DokForge does not copy such files while they change.
- Backups that Dokploy or Coolify made on this server are in its folder. Copy them elsewhere before you delete it.
- If you removed the old platform yourself, run the installer once more with `--beside none`.
- Changed your mind about DokForge? [Remove it](/start/install/#remove-dokforge): the old platform gets the ports back first.

`dok nodes beside --apps <node-id>` lists what moves over together, and `--move APP` moves it. From the command line you can also switch single domains, have DokForge take the ports, and turn the old platform off or delete it. Moving in and copying are in the dashboard.

The sections below go into more detail. On the same server, leave out "Bring the files over" and "Switch".

## 1. Make a key

- **Railway:** make a token on [the Tokens page](https://railway.com/account/tokens) of your account. With **No workspace** DokForge sees all your projects, with a workspace only the projects of that one. A project token is not enough.
- **Dokploy:** make an API key in its settings, as an owner or admin, with **Full access**. With less, Dokploy hides the passwords and DokForge stops. A key reads one organization, so repeat this for each. Leave **rate limiting** off, as DokForge asks once for each app.
- **Coolify:** turn on **API access** in its settings. Then make an API token that may `read` and `read:sensitive`, as an admin of the team. A token reads one team, so repeat this for each.

Delete the key when you are done. DokForge uses it once and does not keep it.

## 2. Read what is there

In DokForge, press **New project** and then **Move them in**. The search box finds it too, as *Move in*. Choose the platform and give the key, with the address of the server for Dokploy and Coolify. Then press **Read the server**, or **Read my projects** for Railway.

You see every project with its apps, databases and Compose files. Under each one is what will be different here. Untick what should stay, and change the names of the projects if you like.

What is stopped at Dokploy or Coolify is not ticked, as it would start here. Coolify may take a minute to notice that an app started or stopped. If Dokploy has several servers, what runs on another one says so: its data has to come [from there](#4-copy-the-databases). Commands that Dokploy runs on a schedule on the server itself or in a database are listed, and end with Dokploy.

## 3. Recreate it

Press **Recreate here**. DokForge makes the databases first, then the apps, then the Compose files, and starts them right away with the variables they have. Leave out what must not run in two places at once, such as an app that sends mail by itself, and bring it over when you switch. You can close the page meanwhile. Something that fails says why. Fix that and press **Try the rest again**: what is there already stays as it is.

| Comes along | Stays behind |
|---|---|
| Projects and environments | Files in volumes |
| Apps from Git and from images, with their build settings | Single files and system folders of the server that an app used |
| Variables, shared variables and secrets | Backups and their settings |
| Databases, with their users and passwords | The data in them, until you [copy it](#4-copy-the-databases) |
| Compose files, with their `.env` | Deploy history, logs and members |
| Domains, with their paths and passwords | Certificates: DokForge gets its own |
| Scheduled commands, turned off | |

Variables that named another app or database there now name the one here. If a password of a database is in them, it becomes a [reference](/guides/environments-and-variables/), so it stays right when you change it.

A folder of the server that an app keeps its files in, such as `../files/data`, becomes a volume here. On the same server, **Copy files** brings its files too.

An app that was built with Nixpacks is built with Railpack here. The start and build commands come along, but look at the first build of those apps.

### From Railway

- **Sealed variables stay behind.** Railway shows their values to nobody. DokForge lists them beside each app: type them in, in the app's **Variables** tab. An app may not start until you do.
- **An app that runs on a schedule** becomes an app that does nothing by itself, with a cron job that runs its command. The job is turned off until you switch.
- **References** between services and to shared variables keep working. One to a public address keeps the address at Railway, with a note, so you can change it.
- **A database on several servers** becomes one database. Give it a [second copy](/guides/databases/) here once its data has arrived.
- **PostgreSQL extensions** that are not part of PostgreSQL itself, such as pgvector and PostGIS, are not in DokForge's databases. Copying a database that uses one fails and changes nothing. Run such a database from an image that has the extension.
- **Storage buckets, functions and uploaded code** do not come along. An app that uses a bucket keeps using the one at Railway, so while you try, an upload or a delete changes the real files. [Move the bucket](#storage-buckets) before you close anything there.
- **Settings in a `railway.json` or `railway.toml`** may be missing: compare the app's settings here with that file. DokForge does not read the file itself.
- **Variables that start with `RAILWAY_`** do not exist here. If your code reads one, set it by hand or use [DokForge's own](/guides/environments-and-variables/).
- **Regions** do not come along. Where an app runs is up to your servers.

## 4. Copy the databases

Press **Copy data** beside a database. DokForge fetches everything with the database's own tools.

From another server, the old database has to be open to other servers for a moment. On the same server it does not.

- **Railway:** open the database's settings and add **Public Access** under **Networking**. If it was there when DokForge read it, the address and port are filled in already. Railway charges for the data that leaves.
- **Dokploy:** open the database and set a port under **Public access**.
- **Coolify:** open the database, and under **Public access** set a public port and make the access public.
- **A database inside a Compose file:** give it a port in that file on the old server, such as `ports: ["15432:5432"]`, and deploy it again. It has its own **Copy data**, under the app it belongs to.

Close it again after the last copy. In the old server's firewall, let only the DokForge server through: some of these databases do not encrypt the connection. Docker's ports go around `ufw`, so use the firewall of your hosting company.

You can copy as often as you like. Each copy replaces what the one before it brought. The same button is in each database's **Database** tab, under **Copy from another server**, for this and any other database.

The old server's backups did not come along: choose a schedule in the same tab.

## 5. Bring the files over

From another server, files in volumes are not copied, so an app that keeps uploads or settings in files starts without them. A file that changes until the last moment has to come over again when you switch.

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
   rclone copy railway:OLD-BUCKET dokforge:files
   ```

3. In each app that uses the bucket, [connect the new storage](/guides/file-storage/#connect-an-app), and change the app's own variables for the address, the keys and the bucket's name.
4. When you switch, run the same command once more for the files that are new.

## 6. Try it

What you try here has your real keys and variables: a test order can charge a real card and mail a real customer. Put test keys in while you try, where a service has them, and the real ones back before you switch.

An app that visitors reach also gets a temporary address, with **Try it** beside it. Your own domains are set up in DokForge already, but they still lead to the old place. An address that belongs to the platform, such as one that ends in `up.railway.app`, stays there. If DokForge [keeps your DNS records at Cloudflare](/guides/domains-and-https/), it leaves the ones that are there alone. A domain that has no record of its own and works through a wildcard is left out, with a note: add it when you switch.

## 7. Switch

1. Stop the apps in the old place that write to its databases, so that nothing is lost. They are offline from now until step 3 has taken effect, so pick a quiet hour.
2. Copy each database once more, and bring over the files that changed. Do not do this again later: it would replace what is new here.
3. Point the domains at the address the page shows, where you manage them. A domain that leads to Railway usually has a CNAME record: delete that and add an A record. Once a domain leads here, it gets a check mark.
4. Turn off every schedule in the old place, also of apps that save nothing. Then turn on the cron jobs in each app's **Cron jobs** tab.

If something is wrong, point the domain back and start the old app again. What people saved here in the meantime stays here, so decide soon. Before you turn the old one off, check that nothing you still need runs only there.

## If it does not work

- **On the same server, visitors do not reach DokForge.** The server's page says what is wrong. Mostly the old proxy does not run, or it could not read a file in its folder: look at the log of its container, `dokploy-traefik` or `coolify-proxy`.
- **It cannot read a repository.** Connect the Git host under **Settings → Git**, then try the rest again.
- **An app cannot find another one.** Look at its variables for the name of a container on the old server, and use a [reference](/guides/environments-and-variables/) instead.
- **Railway allows no more requests.** It counts them by the hour, and its cheapest plans allow the fewest. Try again an hour later, or with a token of one workspace.
- **The copy says the old database could not be read.** Check that its port is open, and that a firewall lets the DokForge server in. A domain behind Cloudflare does not lead to a database: use the server's IP address.
- **A domain has no certificate after the switch.** It comes within a few minutes of the change. Through Cloudflare's proxy, DokForge cannot see the change and may take hours: remove the domain from the app and add it again, which asks at once.
- **A Compose file is in a project of its own.** One of its services has a name that is taken in the project it belongs to, and its services find each other by these names.

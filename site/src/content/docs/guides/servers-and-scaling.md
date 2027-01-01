---
title: Servers and scaling
description: Add servers, connect them in a private mesh, build and store images, clean up disks, move apps between servers, run replicas, let idle apps sleep and create cloud servers.
sidebar: { order: 8 }
---

## Add a server

On the **Servers** page, under **Add a server you have**, choose **Get the command**. It works once, for an hour. The command line can also make one for several servers, or for longer:

```sh
slip token create                  # valid 1 hour, one server
slip token create --ttl 24h --uses 3
slip nodes                         # servers and whether they are connected
```

Paste the printed command on the new server. It needs Docker 25 or later. The server then shows as connected. Each server runs `slip-agent`, which dials out to the control plane.

You can run such a command again on a server that you removed from Slipway: it joins as a new one, and the apps that Slipway still ran there are stopped. Their files stay on the disk.

## A server's page

Choose a server on the **Servers** page to see how busy it is, the last hour to 30 days of its load, what runs on it, and whether its system needs updates.

It also says when the server's clock is more than a minute off. Sign-ins, certificates and the times in logs go by that clock. To set it right and keep it so, run `sudo timedatectl set-ntp true` on the server.

A server that was off for up to six months connects again by itself when you turn it on. After longer than that it may have to be added again.

## System updates

Slipway installs on Ubuntu and Debian, and looks once a day for updates of the system itself on every server. It installs nothing by itself. An Admin can, from the server's page or from the shell:

```sh
slip nodes updates <node-id>                       # look for updates and list them
slip nodes updates --install --security <node-id>  # only those that fix security holes
slip nodes updates --install <node-id>
slip nodes restart <node-id>
```

- Your apps keep running while updates install. The exception is an update of Docker itself, which restarts every app on the server. Slipway leaves those out unless you ask for them, with **Update Docker too** or `--docker`.
- Settings files you changed on the server stay as they are. If an update would remove a package, nothing is installed and you are told why.
- Some updates, such as a new kernel, work only after a restart. The server's page says when that is so. A restart takes the apps on that server down until it is back. Slipway does not restart a server while it runs a backup, a build or a move.

Many Ubuntu servers also install security updates by themselves. The server's page says so when it is the case.

## The private mesh

Servers join a WireGuard mesh, so services reach each other by name from any server: `db.shop.internal` in production, `db.staging.shop.internal` in staging.

- Every server must reach the others on **UDP 51820**. The installer opens it in `ufw`. Open it in your cloud firewall too.
- A project's environment sees only its own services. Other traffic between environments is dropped.
- A server at home behind NAT can join if its `--mesh-endpoint` is a forwarded port.
- `slip-agent --mesh=false` keeps a server off the mesh. It then has same-server names only.

## Builders and the private registry

A builder is a server that builds services from git. Choose one with **Actions**, **Build apps here** on the server's page, where you can also limit what builds may use, or with:

```sh
slip nodes builder --cpus 2 --memory 4g <node-id>
slip nodes builder --off <node-id>
```

Each builder runs a private registry on the mesh and keeps the images it builds. Only your own servers can pull from it, and only the builder itself can change what is in it. A service built from git then runs on any server, and rollbacks need no rebuild. Each registry keeps the 10 newest builds of each service, and any older image a service still uses. Registry images use the builder's disk.

## Image cleanup

Servers delete old images daily, and whenever the disk passes 80% full. They keep the last 3 deploys of each service so rollbacks stay quick. The build cache is capped at 20% of the disk.

Each server's page shows its last cleanup and a **Clean up now** button. From the shell:

```sh
slip nodes prune <node-id>
```

Images Slipway never deployed, such as ones you pulled by hand, are left alone.

## What one app cannot do to a server

An app without a [memory limit](/guides/deploying/) can still not take its server down:

- Apps and databases together may use all of the memory but a tenth, which is kept for the system and Slipway: at least 256 MiB and at most 2 GiB. If they need more, Linux stops one of the apps, not Slipway or your SSH session.
- One app may use a little less than that: a sixteenth less, at most 1 GiB. If it wants all the memory, it runs out by itself and the others keep answering. Several hungry apps can still slow each other down, so give those a limit.
- Docker keeps the last 30 MB of what each container writes. Slipway's [stored logs](/guides/logs-metrics-alerts/) are separate and go back further.
- An app may have 4096 processes and threads.

To keep memory and CPU for the apps that matter most, [reserve some for them](/guides/deploying/#memory-and-cpu). A server's page lists the services on it by the memory they use, the hungriest first.

This applies to each app from its first deploy after you upgrade. The memory kept back needs Docker's systemd driver on cgroup v2, the default on Ubuntu 22.04 and later and Debian 12.

## Move an app to another server

Move an app or a database with its files under **Settings → Server → Move to another server**, or with:

```sh
slip move photos srv-2             # by the server's name or ID
slip move --cancel photos          # until it starts on the new server
```

1. The new server checks that it can reach the old one and has room. The app still runs.
2. The app stops and its files are copied over the private mesh. Its domains show a maintenance page, and no outage alert is sent. It is offline for as long as the copy takes, so pick a quiet moment for a large one.
3. Every file is checked, and the app starts on the new server.

If anything goes wrong, the app starts again on the old server, whose files were only read. If the app had already been told to start on the new server, that server stops it first, so it never runs twice. Its copy of the files then stays there until you delete it, in case the app saved something.

**If the new server breaks down while the app starts there,** Slipway waits for it, because the app may still be running on it. If it is off for good, choose **It will not come back** on the app's page, or:

```sh
slip move --cancel --force photos  # start it on the old server without waiting
```

The app then has its files from before the move. Make sure the broken server stays off. Slipway accepts this once the server has been away for 5 minutes.

**Finish the move.** The old server passes visitors on to the new one, so keep it switched on until you have changed the DNS. The app's settings show the address to use and where each domain points now. Then choose **Clean up**, or:

```sh
slip move --clean-up photos        # deletes the old copy
```

Slipway does not clean up while a domain still points at the old server, while the new server is not connected, or when the old copy may be the only one with what is in it, unless you add `--force`.

**Go back to a copy.** If the server an app moved to breaks down for good, the old server still has the files from before the move, unless you cleaned up. Remove the broken server, then start the app on that copy:

```sh
slip move --use-copy photos srv-1  # use the files srv-1 has, copy none
```

In the dashboard, move the app to that server as usual. Slipway says when it will use the copy there.

- **Free addresses** ending in `sslip.io` contain the old server's IP address. Give the app a new one before you clean up.
- **A public database** gets the new server's address. Change it in the clients that connect from outside.
- An app with replicas, a preview, and an app that shares a volume with another one cannot be moved.
- An app with files needs both servers on the private mesh, and a database needs both to have the same type of processor.
- Special attributes and access lists (xattrs and ACLs) that an app set on its files are not copied. Owners, permissions, times and links are.

## Replicas

Run a service on several servers:

```sh
slip scale web 3                   # 1 to 20 replicas
slip scale --project shop --environment staging web 2
```

You can also set Replicas in the dashboard, `replicas = 3` in `slipway.toml`, or `deploy.replicas` in Compose.

- Each replica goes on its own server while there are enough.
- Every server running a replica serves the service's domains and shares requests among all replicas. Point each domain's DNS at each of those servers, or let Slipway do it. See [Domains and HTTPS](/guides/domains-and-https/).
- A replica that has not passed its health check gets no traffic.
- **Volumes and databases run as one.** A service with volumes, or a database, cannot have replicas. Keep its data in a managed database or object storage instead.
- Deploys reach the replicas one at a time, each passing its health check first. If one fails, all roll back.
- A server that has been offline for 2 minutes has its replicas started on the others. They spread out again when it returns. A service without replicas waits for its server.
- Copies of an environment and previews start with one replica.

## Automatic scaling

Instead of a fixed number, let the number of replicas follow how busy the service is. In the app's **Settings**, under **Replicas**, choose **Automatic**. Or use the command line:

```sh
slip scale --min 2 --max 6 web                    # each at about 70% of its CPU
slip scale --min 2 --max 6 --cpu 50 web
slip scale --min 1 --max 10 --requests 600 web    # each gets about 600 requests a minute
slip scale --off web                              # keep the number it has now
```

In `slipway.toml` it is `autoscale = { min = 2, max = 6, cpu = 70, requests = 600 }`, with `cpu`, `requests` or both. A service there with `replicas` instead stops scaling automatically.

**What it goes by.** CPU is a share of the service's CPU limit, or of one core if it has none. [Set a limit](#memory-and-cpu-limits) so that the number means what you expect. Requests suit an app that waits for a database or another service most of the time. With both, it runs the larger number of replicas.

**When it changes.** It adds replicas when two full minutes in a row need more, and removes some when ten minutes did with fewer. A rush of one minute changes nothing. So it takes about three minutes until more replicas start, and longer if a server has to download the image first. Let it always run enough for what comes suddenly.

**Room.** The fewest replicas are placed like a fixed number. More only start on servers that are connected, not busy, and have the memory for one more. When there is no room, the settings say how many it wants. Slipway does not buy servers by itself.

**Domains.** Point the DNS at the servers of the fewest replicas. They are always there, and send visitors on to the others. The settings name them, and Slipway does it for the records it manages. For an app that must stay up when a server fails, run at least two.

**Removing a replica.** It gets no new visitors for 30 seconds, and only then stops. Open connections such as WebSockets are cut when it stops, as in a deploy, so clients should connect again.

Every change is in the project's **Activity** with its reason, such as "replicas 2 → 4, busy: 91% CPU each". What cannot have replicas, such as a database or a service with volumes, cannot scale automatically, and a service that does never sleeps. Requests are counted from the request logs: while those are off, Slipway adds replicas by CPU only and removes none.

## Sleep when nobody visits

An app that few people open can stop while nobody visits it, so it uses no memory or CPU, and start again for the next visitor. Its files are kept. What it held only in memory is lost, such as the logins of some apps. In the app's **Domains** tab, under **Sleep when nobody visits**, choose a time from 5 minutes to a day. From the command line you can set any time up to 7 days:

```sh
slip service sleep --after 15m web
slip service sleep --after never web
slip service wake web                 # start it now
```

In `slipway.toml` it is `sleep_after = "15m"`. Nothing sleeps unless you ask, and changing this deploys nothing.

**What visitors notice.** The first one waits while the app starts; the app's page shows how long that took the last time. Everyone who comes meanwhile waits for the same start. A browser that waited 12 seconds shows a page that says the app is waking up, and loads again by itself.

**What counts as a visit.** Requests to the app's domains, and open connections such as WebSockets. Slipway's own uptime checks neither wake it nor keep it awake, and count it as up. Visits by search engines and by outside monitoring services do count, so an app that is checked every few minutes from elsewhere never sleeps.

:::caution
Do not put an app to sleep that works by itself, such as one that sends emails on a timer or handles a queue: that work stops with it. Requests from your other services over the private network do not wake it either.
:::

Databases do not sleep, nor do services without a domain, with published ports with several replicas, or that scale automatically. [Previews](/guides/previews/#let-idle-previews-sleep) can have a time of their own. Your servers need an up-to-date Slipway agent: upgrade them first.

## Cloud servers

Slipway can make servers at Hetzner or DigitalOcean. It needs an admin and an API token for the provider.

```sh
echo "$HCLOUD_TOKEN" | slip cloud token set hetzner   # or digitalocean
slip cloud options --region fsn1 hetzner              # regions, sizes and monthly prices
slip cloud create --provider hetzner --region fsn1 --size cx22 web-2
slip cloud                                            # providers and the servers Slipway made
```

In the dashboard, use **Create server** on the Servers page. `--image` picks the system. The server installs Docker and `slip-agent` and joins by itself in a few minutes. It needs no SSH key. One that has not joined after 20 minutes is marked failed, and it may still cost money.

```sh
slip cloud rm web-2                   # destroy one that has not joined
slip nodes remove <node-id>           # move services, then destroy it at the provider
slip nodes remove --keep <node-id>    # forget it; the server keeps running
slip cloud token rm hetzner
```

When you remove a server Slipway made, its services move first. Slipway destroys the server once they run elsewhere. Servers you added yourself are never touched at a provider.

If Slipway gets no answer from the provider while it makes a server, it looks for it there afterwards, so a server you pay for is not left out of the list.

## Remove a server

Services without files move to other servers by themselves. Files do not: a database, or an app with a volume, keeps its data on the disk of one server. So Slipway refuses to remove a server with such files, and names the services they belong to, with their last backup.

- **To keep the data,** [move each of them](#move-an-app-to-another-server) first, then remove the server.
- **To do without it,** tick that in the dialog, or add `--delete-data`. This is also the way when the server is lost: if its disk is gone, so is what was only on it. Each of those services then waits until you choose a server for it, and starts there empty. [Restore its backup](/guides/backups-and-restores/) if it has one.

```sh
slip nodes remove <node-id>                 # refused while files are only there, and says whose
slip nodes remove --delete-data <node-id>   # without them
```

A server that Slipway made is destroyed with its disk. On any other, and with **Keep it running**, the files stay on the disk, where Slipway no longer reaches them.

## Learn more

- [ADR-016: Mesh](/adr/0016-mesh/)
- [ADR-017: Registry](/adr/0017-registry/)
- [ADR-025: Image cleanup](/adr/0025-image-cleanup/)
- [ADR-034: Replicas](/adr/0034-replicas/)
- [ADR-044: Cloud servers, DNS records and wildcard certificates](/adr/0044-cloud-servers-dns-and-wildcards/)
- [ADR-060: Moving a service](/adr/0060-moving-a-service/)
- [ADR-131: Data outlives what it was made for](/adr/0131-data-outlives-what-it-was-made-for/)

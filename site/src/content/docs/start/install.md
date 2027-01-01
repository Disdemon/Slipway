---
title: Install
description: Install Slipway on a server, make the owner account, sign the CLI in, and add more servers.
sidebar: { order: 2 }
---
## What you need

- A server running **Ubuntu 22.04, 24.04 or 26.04, or Debian 12 or 13**, amd64 or arm64, with a public address. Nothing else needs to be installed. Each change to the installer is tried on Ubuntu 22.04 and 24.04. Ubuntu 26.04 and Debian are not tested by us yet.
- Ports **80 and 443** open to the internet, so that people can reach your apps.
- If you add more servers: **TCP 7443** open on this first server, where the others connect to it, and **UDP 51820** open between all of them. The installer opens these in `ufw`; open them in your cloud's own firewall too.
- Optionally, a DNS name pointing at the server, such as `slip.example.com`.

## Install

```sh
curl -fsSL https://github.com/Disdemon/Slipway/releases/latest/download/install.sh | sudo sh -s -- --domain slip.example.com --email you@example.com
```

The installer:

1. installs Docker if it is missing;
2. runs Postgres for slipd in a container;
3. installs `slipd`, `slip-agent` and `slip`, and runs them under systemd;
4. joins this server to its own control plane, so it runs apps too;
5. serves the dashboard at `https://slip.example.com` through the server's edge proxy, with a certificate from Let's Encrypt (`--email` is given to it);
6. prints a **setup code**.

The installer only installs releases signed by Slipway's release workflow: see [Verifying releases](/operations/verifying-releases/), which also shows how to check the script before running it.

Without `--domain`, the dashboard is at `https://<server-ip>.sslip.io`, a name that points at the server's address. You can [give it a domain of your own](/guides/domains-and-https/#a-domain-for-the-dashboard) later, in the dashboard. `--version vX.Y.Z` installs a given release instead of the latest.

### Look first, on a server that is in use

`--check` says whether anything on the server would be in the way, such as a taken port or another WireGuard, and how to solve it. It changes nothing. On a server with Dokploy, add `--beside dokploy` at the end, and with Coolify `--beside coolify`:

```sh
curl -fsSL https://github.com/Disdemon/Slipway/releases/latest/download/install.sh | sudo sh -s -- --check
```

### If ports 80 or 443 are taken

Slipway serves your apps itself, so it needs ports 80 and 443. If a web server or another hosting panel already has them, the installer says which program it is and stops before changing anything. Then either:

- if it is Dokploy or Coolify, add `--beside dokploy` or `--beside coolify`: Slipway runs beside it, you [move over one app at a time](/guides/moving-in/#on-the-same-server), and then Slipway removes it;
- use a separate server, which is the simplest;
- stop the other program first; the sites it serves go offline;
- or, if the server has a second IP address that nothing uses, add `--address THAT_IP`. Slipway then takes the ports on that address only. The other program must leave that address free, which a web server that listens on every address does not.

Point your domains at the address you gave. To change it later, run the installer again with another `--address`.

## Make the owner account

Open the dashboard and enter the setup code to make the owner account. Or, from the server's shell:

```sh
sudo slipd admin create --email you@example.com      # asks for a password
```

## Sign the CLI in

On your computer, with `slip` installed:

```sh
slip --server https://slip.example.com login
slip nodes                                          # the server shows as connected
```

Use the `https://` address: with `http://`, others on the way can read your password, and `slip` warns you. An address without either is taken as `https://`.

For CI, make an API token in Settings or with `slip tokens create ci`, and pass it as `SLIP_TOKEN`.

## Add servers

On the **Servers** page, under **Add a server you have**, choose **Get the command**. Or from the command line:

```sh
slip token create                                   # prints a join command
```

Run the printed command on the new server, as root. It installs Docker and `slip-agent` and joins the server; it shows on the Servers page and in `slip nodes`. If it cannot connect, check that the first server's port 7443 is open in your cloud's firewall. Slipway can also make servers for you at Hetzner or DigitalOcean: see [Servers and scaling](/guides/servers-and-scaling/).

## Upgrade

From **Settings → Updates**, with `slip upgrade latest`, or with `sudo slipd upgrade` on the server. Running the installer again does the same. See [Upgrades](/operations/upgrades/).

## Remove Slipway

On the server, as root. It lists what it will remove and asks before it does:

```sh
curl -fsSL https://github.com/Disdemon/Slipway/releases/latest/download/install.sh | sudo sh -s -- --remove
```

Your apps in Slipway stop, so their sites go offline. Everything else on the server stays as it is. If Slipway took ports 80 and 443 from Dokploy or Coolify, that gets them back first, and the old apps answer again if you start them. They do not have what was saved in Slipway. If you deleted the old platform, there is nothing to go back to. The data of your apps and databases and Slipway's own settings stay, so installing it again brings everything back. To delete those too, for good, add `--delete-data`.

## Learn more

- [ADR-015: Install](/adr/0015-install/)
- [ADR-016: The mesh](/adr/0016-mesh/)

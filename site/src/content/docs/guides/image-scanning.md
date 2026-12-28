---
title: Image scanning
description: Find known security holes in the images your apps run, and stop a deployment that brings a bad one.
sidebar: { order: 17 }
---

Your app is built on software by others: a base image, its packages and your libraries. When a hole in one of them becomes known, Slipway can tell you, and can keep a new version with a serious one from going live.

## Turn it on

It is off at first. An Admin turns it on in **Settings → Image scanning**.

Each server then fetches the scanner, [Grype](https://github.com/anchore/grype) (33 MB), and a public list of known holes (about 240 MB, renewed daily). The first time, a server needs about 7 GB of free disk for a while. Images are looked at on the server that runs them, and nothing about them leaves it.

Every app and database is scanned within the day, and again each day after, because new holes are found in images that have not changed.

## Read the result

Open an app and choose **More → Security**, or run:

```sh
slip scan --project shop web          # holes that have a fix
slip scan --project shop --all web    # also those without one
slip scan --project shop --now web    # look again first
```

- **Have a fix** lists what you can do something about, worst first: the package, the version you have, and the one that mends it.
- **No fix yet** lists what nobody has mended. Come back later.
- **Used in attacks** marks holes known to be used by attackers. Start with those.

Under each hole the page says where it sits, which tells you how to close it:

- **System** packages come with the image your app is built on. Change the `FROM` line of your Dockerfile to a newer version of that image, or build again if the line names no exact version, and push.
- **Library** packages come with your app's own code. Update them there, for example with `npm update cross-spawn` or `pip install --upgrade requests`, commit and push. A library you never chose may come with another one: update that.
- For a **ready-made image**, deploy a newer version of it. Only its makers can change what is inside.

## Stop a deployment

In the same settings you choose what stops a deployment:

| Choice | A new version is stopped when |
|---|---|
| Never | |
| Critical holes | it has a critical hole that has a fix |
| Critical and high holes | it has a critical or high hole that has a fix |

The new version then does not go live, and the one before it goes on running. **Deployments** shows it as **Stopped**, and **See holes** lists why.

- Only an image that has not run here before is held for its scan. Changing a variable or going back never waits.
- If the scan cannot run, for example because the list cannot be fetched, the deployment goes ahead and its details say so.
- Databases are scanned, but never stopped.

## Accept a hole

Some holes do not matter for your app, for example one in a program it never starts. Click **Accept** beside it. It no longer counts and no longer stops this app; others are not affected. You find it under **Accepted**, where **Undo** takes it back.

For a stopped deployment, **Accept it and deploy** does both. From a terminal:

```sh
slip scan accept --project shop --deploy 12 web CVE-2024-1234
slip scan accept --project shop --undo web CVE-2024-1234
```

It takes the Developer role, and is written in the [audit log](/guides/activity-and-audit/).

## Get told

The alert rule **Critical hole in an image** (`image_holes`) fires when an app that runs has a critical hole with a fix, and ends when you deploy a version without it or accept it. Like other [alerts](/guides/logs-metrics-alerts/), it reaches your inbox and your channels.

## What it does not do

It finds holes that are known and published. It does not read your own code, and "none known" does not mean safe.

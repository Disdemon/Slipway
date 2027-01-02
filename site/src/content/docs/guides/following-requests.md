---
title: Follow a slow request
description: See which app, query or call a slow or failed request waited for.
sidebar: { order: 14.5 }
---

A page takes two seconds. Is it the app, its database, or another app it asks? DokForge can follow requests through all of your apps and show what each did and for how long. The record of one request is called a trace.

## Turn it on

1. Open a project and choose the **Traces** tab.
2. Choose the apps. Take all that work on the same requests: where one is left out, its part of the way is missing.
3. Choose **Follow their requests**. Each app is deployed again. Its code stays as it is.

Then open one of your pages. The request is in the list a few seconds later.

You can also use a service's Settings → Requests, or the command line:

```bash
dok traces on --project shop web api
dok traces off --project shop web api
```

In `dokforge.toml`, write `trace = true` for a service.

| Written in | What you see |
|------------|--------------|
| Node.js, Python, Java, .NET | Its queries and calls, with nothing to add. |
| Go, Rust, PHP, Ruby and others | How long it took. For the steps inside, [add OpenTelemetry to it](#apps-in-other-languages). |

Databases need no setting: you see their time in the app that asked. Websites [without a container](/guides/deploying/#websites-without-a-container) and services that run once have nothing to follow.

## Find a request

The list shows the newest requests, or the **slowest** first. You can pick an app, a time range, how long they took, only failed ones, or a part of the address. In the chart above it, each dot is a request, and the slow ones are at the top.

There are two more ways in:

- In the logs, open a request and choose **See what was done for it**.
- In an app's Metrics, under its slowest pages, choose **What the slowest waited for**.

## Read it

- **The sentence at the top** says what stands out: the same query many times, one call that took most of the time, or where a failure began. **Show it** takes you to that step.
- **Where the time went** adds up each app's own work and each database, so the total is what the visitor waited for.
- **What was done, step by step** has each step under the one that asked for it. Click a step for its whole query, its error, or what the app printed at that moment.

A `?` in a query stands for a value that DokForge left out.

What to do about it is mostly a change in the app's code: one query for all products instead of one for each, an index for a slow query, or a shorter wait for somebody else's service. If you don't write the code yourself, send **Copy link** to whoever does. They need access to the project.

Steps of your framework, such as its middleware, are hidden. **Show every step** brings them back.

On the command line, `dok traces --slowest` lists requests, and `dok traces` with an ID prints one. [AI tools](/guides/ai/) can read them as well, so you can ask why a page is slow.

## What is stored

- Each server keeps the steps of its own apps for 3 days, at most 256 MB of them. Nothing is sent to anybody else.
- Queries are stored without the values in them, and Redis commands with only the first part of a key. Addresses are stored without what follows the question mark.
- Headers, visitors' IP addresses, and everything named like a password or token are left out.

The text of an error is stored as the app wrote it. If yours put personal data into error messages, it is in there. Everybody who may see the project's logs can see its requests.

## What it costs

An app that is followed uses some more memory and CPU, and starts more slowly. How much depends on the app, so compare its Metrics before and after.

For a busy app, follow only some of its requests: under **How many** in its settings, or with `dok traces on --every 16 web`. The app that a visitor reaches first decides for all the others on the way. With one in 16, a rare slow request may be missed.

## Apps in other languages

An app that has OpenTelemetry built in needs no more settings. DokForge gives it the usual variables, such as `OTEL_EXPORTER_OTLP_ENDPOINT`, and takes traces over HTTP (`http/protobuf`). OpenTelemetry's site has [instructions for each language](https://opentelemetry.io/docs/languages/).

Choose **Another: it records itself** under **Written in** if a Node.js, Python, Java or .NET app has it built in already. Otherwise steps may be there twice.

If you set the address yourself, your app sends its traces there and not to DokForge.

## When nothing shows up

- **The app was not asked for anything yet.** Open one of its pages.
- **The line above the list says why.** It names apps that cannot be recorded, and the reason.
- **The language was not found.** Choose it under **Written in**.
- **The app's program is one file made for one system**, such as a .NET app published as native code. Nothing can be loaded into it. Add OpenTelemetry to the app.
- **The app starts Node.js with cleared variables.** The recording is loaded by `NODE_OPTIONS`, so it has to reach the program.
- **Its server runs an older DokForge.** [Upgrade it](/operations/upgrades/).

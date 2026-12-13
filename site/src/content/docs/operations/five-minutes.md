---
title: The five-minute install
description: How we time "a fresh server to a live app over HTTPS", and how to run the measurement yourself.
sidebar: { order: 4 }
---
The goal: from a new server with nothing on it, to an app answering over HTTPS with a real certificate, in under five minutes. It is measured, not guessed.

## What is timed

[`test/five-minutes/measure.sh`](https://github.com/Disdemon/Slipway/blob/main/test/five-minutes/measure.sh) runs on a new server, as root, and times four stages:

| Stage | Ends when |
|---|---|
| Install | The installer has finished and the dashboard answers over HTTPS |
| Owner account and sign-in | `slipd admin create` made the account and `slip login` signed in |
| Deploy | `slip run` returns: the app's container passed its health check |
| HTTPS answering | `https://hello.<dashboard domain>/` answers with a certificate `curl` trusts |

It installs exactly as [the install page](/start/install/) says, with no `--domain`, so the dashboard is at `<ip>.sslip.io` and the app at `hello.<ip>.sslip.io`. The app is `nginx:1.27-alpine`. It prints each stage's seconds and a JSON line, and exits 1 if the total is over the budget (300 seconds).

## Run it yourself

On a new Ubuntu 22.04/24.04 or Debian 12 server with a public address:

```sh
curl -fsSL https://raw.githubusercontent.com/Disdemon/Slipway/main/test/five-minutes/measure.sh | sudo sh
```

It makes an owner account with a random password nobody sees, so throw the server away afterwards.

## Run it in CI

The **Five minutes** workflow rents a server at Hetzner Cloud, waits for it to boot, runs the script there, writes the timings to the run's summary, and deletes the server and its SSH key, even when the run fails. It runs only when started by hand, since each run costs a few cents.

1. Make a Hetzner Cloud project for it, and an API token with **Read & Write**.
2. Add it to the repository as the secret `HCLOUD_TOKEN`.
3. **Actions → Five minutes → Run workflow**, choosing the release, location, server type and budget.

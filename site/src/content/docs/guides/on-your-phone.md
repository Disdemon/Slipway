---
title: DokForge on your phone
description: Install the dashboard as an app, get a notification when something needs you, and approve a fix from wherever you are.
sidebar: { order: 21 }
---

The dashboard works on a phone as it does on a computer. Install it, and it opens from its own icon. Turn on notifications, and it tells you when something needs you. There is nothing to get from an app store.

## Set it up

Open your dashboard on the phone, sign in, and go to **Menu → Settings → Your devices**.

**On an iPhone or iPad** (iOS 16.4 or later), install it first, as Apple allows notifications only then:

1. In Safari, tap **Share**, the square with an arrow pointing up, then **Add to Home Screen**. In newer versions of iOS, Share may be under **•••**.
2. Open DokForge from the Home Screen and sign in there.
3. Go to **Menu → Settings → Your devices** again, and tap **Turn on notifications**.

**On Android**, tap **Install** on that page, then **Turn on notifications**. If the button is not there, your browser's menu has **Install app** or **Add to Home screen**.

**On a computer** it works the same in Chrome and Edge. In Safari on a Mac, choose **File → Add to Dock**. Firefox can notify you, but may not offer to install.

**Send a test** shows that it arrives. Do this on every device that should tell you.

## What you get notified about

Choose for each device:

| | Who can choose it | When |
| --- | --- | --- |
| **Alerts** | Everyone | An app stops, a deploy fails, a disk fills up: whatever your [alert rules](/guides/logs-metrics-alerts/#alert-rules) watch, in the projects you can open. When it is over, the notification changes without a sound. |
| **Fixes to approve** | Developers and up | The [AI proposes a fix](/guides/ai/) that waits for a person. This needs the AI set up, with your own key. If you asked for the change yourself, you are not notified. |
| **New versions** | Admins | A newer DokForge is out. |

Tap a notification and DokForge opens at what it is about, and marks it as read in your inbox. For a fix that is the plan itself, with **Approve and run** and **Deny**. Approving happens in DokForge and not on the lock screen, so your phone's lock protects it.

## Several devices, and an old one

**Your other devices** lists the rest. Remove one you no longer have. That stops its notifications, but it stays signed in. If you lost it, change your password in **Settings → Account**: that signs out every other device. It also removes your API tokens, disconnects your AI tools and stops notifications everywhere, so set those up again where you need them.

Signing out on a device ends its notifications too.

## Who can read them

Notifications on the web go through a service of whoever made the browser, such as Google, Apple, Mozilla or Microsoft. DokForge encrypts each one so that only your device can read it. The service learns that your DokForge sent your device something and when, not what it says.

## When nothing arrives

- **Your devices** says why the last one did not arrive.
- Look at the phone's own settings: notifications for DokForge may be off, or silenced by a focus mode.
- The dashboard's address must start with `https://`. The one the installer gives you does.
- Your server must be able to reach the browser maker's service. A firewall that blocks outgoing connections stops it.
- If your dashboard can be reached only at home or through a VPN, notifications still arrive, but tapping one works only there.

To tell a whole team, use a [channel](/guides/logs-metrics-alerts/#channels) such as Slack, email or Telegram.

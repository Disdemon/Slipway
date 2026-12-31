# ADR-115: Slipway on your phone

**Status:** Accepted

## Context

What needs someone rarely waits until they are at a desk. The inbox
([ADR-068](0068-inbox.md)) shows it to who opens the dashboard, and channels
([ADR-014](0014-observability.md)) tell a team in one place, set up by an Admin. Nobody could
have their own phone tell them, and approving a fix from there meant a browser tab with
controls at the top of the screen.

## Decision

**The dashboard itself, installed from the browser.** No app in a store: there is one
dashboard, and it is the version that runs on the server. Phones get a bar at the bottom in
place of the one at the top, and the room around notches is respected.

**Notifications by Web Push**, the standard every browser has, sent by slipd with
`webpush-go`.

- Each member turns them on for each device. A device can be told of alerts, fixes to approve
  and new versions, and gets no more than the member's inbox would show: the same roles and
  projects, looked up when it is sent.
- slipd makes one key pair, by which push services know it. The private key, a device's
  address and its keys are encrypted in the database like other secrets, and never shown.
- Messages are encrypted for the one device (RFC 8291). The browser maker's service sees when
  one was sent, not what it says. slipd gives Slipway's repository as the contact, and not the
  owner's email address.
- slipd sends only to the services of Google, Apple, Mozilla and Microsoft. A browser says
  itself where its messages go, so without that list a member could make slipd call any address
  inside its network.
- Turning on, changing and removing a device is in the audit log. An API token cannot do it: a
  token can be limited to a project, and a device is told of all its member may see.
- A new password removes the member's devices, as it ends their sessions. Signing out removes
  the one it happens on.
- When a push service says that a device is gone, slipd stops asking and keeps the device in
  the list, so that its owner sees why nothing arrives. The dashboard mends it when it is opened
  there.

**Approving happens on the page, not in the notification.** Buttons on a lock screen would
let whoever holds the phone run a change, and iPhones do not show them.

**The service worker does nothing but show notifications.** It keeps no copy of the dashboard:
one that is out of date after an upgrade is worse than one that needs a connection.

## Consequences

- Notifications need https, which every installed Slipway has, and a server that can reach the
  push services.
- On an iPhone they work only once the dashboard is on the Home Screen.
- A session can run out while notifications go on. Tapping one then asks to sign in first.
- An installed dashboard is called Slipway, also for a team that gave it another name.
- A message about something that ended replaces the first one without a sound.

## Alternatives considered

- **An app for each kind of phone.** Two more programs to build and get approved, which would
  need a service of ours between a server and its owner's phone.
- **Only channels.** ntfy, Pushover and Telegram reach a phone today, for the whole team, set up
  by an Admin, and lead to a link in a browser.
- **Keeping the dashboard for use without a connection.** What it shows would be old exactly when
  it matters.

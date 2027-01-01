# ADR-083: Updating apps from the Marketplace

- **Status:** Accepted
- **Date:** 2026-12-23

## Context

An app deployed from a template was on its own from then on. DokForge did not
remember which template it came from, so nobody heard of a newer version, and
updating meant finding the right image by hand, for each of the app's services.
A new version often needs more than a new image: another variable, another
start command, or a worker it did not have before.

Applying the template's new file over the app would do all of that, and undo
everything the person changed since.

## Decision

**DokForge remembers the template** and the inputs an app was deployed with,
beside the file it already kept. When the template, filled in with the same
inputs, says something else than that file, there is an update.

**An update compares three things**: the file as it was deployed, the
template as it is now, and the service as it runs.

- What the template did not change is not touched.
- What it changed is changed, if the service still has what the template gave
  it.
- What somebody has set otherwise since stays, and is listed with what the new
  version has.

This goes setting by setting and variable by variable, not service by service.

**It is shown before it is made.** The dialog lists every change, asks for
inputs that are new, and deploys when the person agrees. The update they agree
to is named by a hash, so one that changed meanwhile is refused. It does not
wait with other changes (ADR-065): it has just been reviewed.

**Some things are left to people**, and the dialog says which:

- A database's version. Its data does not move by itself.
- The port a domain leads to, a further domain, and paths of a domain.
- A service the new version no longer has. It keeps running until somebody
  removes it.

**Secrets that exist are never made anew.** One that the template asks for now
is made if the service has no variable of that name. A value that data may be
encrypted with stays, even if the template now keeps it in another way. A
variable that the template has made a secret becomes one, with the value it has.

If a service cannot be updated, the app stays at the version it had, with the
reason, and the next try goes on from there.

An app whose file somebody replaced with their own no longer belongs to its
template, and gets no updates.

## Consequences

- Updates are never made on their own. A new version can change an app's data
  in a way that going back does not undo, and the dialog says so.
- Apps deployed before this have no template on record. They go on as before.
- A template whose catalogue was turned off or removed has no updates.
- DokForge says that there is a newer version of the template. It does not look
  for newer images than the template names.

## Alternatives considered

- **Apply the new file as it is.** Simple, and it throws away what people set.
- **Only change images.** It misses the variable without which the new version
  does not start.
- **Update by itself at night.** People find a broken app in the morning, and
  data that cannot go back.

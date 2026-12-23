# ADR-060: Moving a service to another server with its files

- **Status:** Accepted
- **Date:** 2026-12-22

## Context

A service with volumes stays on the server its files are on. Until now the only
way off was to pin it to another server, where it started with empty volumes
and no warning, and to copy the files by hand. People need to move an app when
its server is full, slow or going away.

What matters, in this order: no data is lost, the app still runs if anything
goes wrong, and it is offline as briefly as that allows.

## Decision

**A move is a job of its own**, not a deploy: `slip move NAME SERVER`, or a
button in the service's settings. It goes through these steps:

1. **Preparing.** The service runs as usual. The new server checks that it can
   reach the old one, that there is room, that nothing of someone else's is in
   the way, and gets the image.
2. **Copying.** The service stops, so its files hold still. Its domains show
   the maintenance page, cron runs wait, and alerts and uptime checks do not
   count it as down.
3. **Starting.** It starts on the new server and must pass its health check.
4. **Returning**, if it does not start there: the new server stops it and says
   so, and only then does the old one start it.
5. **Succeeded**, or **failed**: then it runs again where it was.

**The old server's files are only read.** Going back is therefore always
possible, and takes only a start. Whatever fails in the first three steps ends
in going back, and so does canceling, up to the start on the new server. A copy
the service never started on is deleted then. One it did start on is kept until
someone deletes it, since the service may have written to it.

**It never runs in two places.** The new server is told to start the service
only after the old one has said that it stopped it, and the other way round. A
server says so when its reconcile loop and cron runner have finished with the
current desired state, and no container of the service is left running. That
also covers a container that was about to start when the order came.

**The copy counts only if nothing could write to it.** The old server looks
again after the last byte: if a container with the volumes started meanwhile,
the copy is thrown away and made again.

**A move does not go back because the new server went silent while starting.**
The service may be running there and taking writes. Two copies that both take
writes are worse than waiting. When it reconnects it gets the full time to
start again. If it is off for good, someone has to say so, with
`slip move --cancel --force` or in the dashboard. Slipway refuses that while the
server is connected, and refuses to remove the server before.

**The files go straight from server to server**, over the private network, as
one tar stream under mutual TLS with the cluster's certificates. Only the
server that the move names can ask for them, and only while the move is at that
step. Both ends hash every file, and the copy counts only if the lists are the
same. The new server remembers a finished copy, so that an agent that restarts
never copies again over files in use. Each move has a random ID, so that one
with the same number from before a restore of slipd is not mistaken for it.

**The old server keeps its copy** and passes visitors of the service's domains
on to the new one, until someone cleans up. Slipway looks up where the domains
point, says what to change, and does not clean up while one still points at the
old server, unless forced. Moving back replaces the old copy with the current
files, but no other volume that has the same name.

**A copy the current files do not come from is protected.** Slipway marks a copy
as stray when the service may have written to it before it went back, and when
the server with the service's files is removed. A stray copy may be the only one
with what is in it. No move replaces it, and a clean-up needs force, or is
refused altogether while the service is on no server. A clean-up that still
waits for its server is called off. `slip move --use-copy` starts the service on
such a copy, through the same steps but without copying, and the files it had
until then become the stray copy, like every other copy left elsewhere. A copy
that a later move began to replace and did not finish is not offered for this.

**Pinning a service that has files to another server is refused**, with a
pointer to `slip move`.

Services without files move the same way, with nothing to copy.

## What cannot be moved

A service with several replicas, a preview, one with a deploy, backup, restore
or cron run in progress, and one that shares a volume with another service.
Files do not move between servers that are not both on the private network. A
database does not move between processor types, since its files may differ. Both
agents must know about moves: slipd says which server to upgrade.

## Consequences

- The service is offline for as long as the copy takes.
- If the new server breaks down while the service starts there, the service
  stays offline until that server returns or someone gives it up.
- A public database's address changes with its server.
- Free addresses contain a server's IP address and cannot move along. The
  service needs a new one before the clean-up.
- Extended attributes and ACLs that an app sets on its files are not copied, as
  with volume backups.

## Alternatives considered

- **Copy twice**: once while it runs, then only what changed. It would shorten
  the time offline for large volumes. It can be added to the same steps later.
- **Through slipd, or through the backup bucket.** Every byte would travel
  twice, and the bucket would be needed to move anything.
- **Delete the old copy when the move succeeds.** Visitors still arrive at the
  old server then, and nobody has checked the new one yet.

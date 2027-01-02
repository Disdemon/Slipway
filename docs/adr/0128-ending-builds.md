# ADR-128: Ending builds that do not end

- **Status:** Accepted
- **Date:** 2026-12-31

## Context

A builder makes one build at a time. Three things could stop it, or leave a build waiting,
for good:

- A build that hangs, such as a test that waits for input. Nothing ended it, and every
  app that builds on that server waited behind it. The only way out was to start another
  build of the same app.
- A builder that is offline. Builds were still given to it, and those it had waited until
  it came back. Builds of a server that was removed waited for nobody.
- A webhook delivery that comes late, out of order, or again. DokForge took each one for the
  newest state, so an old commit could replace a newer one, and the preview of a closed
  pull request could come back.

## Decision

### A time limit

**A build may take an hour**, or what its service says, from a minute to a day. The limit is
kept with the service's source, beside how long it waits for CI, so it needs no migration.
Changing it builds nothing and counts from the next build.

The agent stops the build, because only it can end the command. Docker lets a command run
on when the one who started it goes away, so the agent ends the command inside BuildKit's
container itself. Waiting for a turn does not count.

dokd gives a running build up ten minutes after its limit. That covers an agent from
before there was a limit, and a server that went away during the build.

### Cancel

A Developer can cancel a build that waits for CI, waits for its turn or runs. It leaves the
builder's desired state, which has always made the agent stop it, so agents need no upgrade for
this. The build says who canceled it. The commit's status does not, as other people can read
it.

### Builders that are gone

Builds go to a builder that is connected, if there is one. Every 15 seconds dokd looks at
those that wait on a server offline for two minutes, as long as a replica waits, and
**moves them to another builder**. With no other, the build says which server it waits for,
and fails after a day.

- A service's server that is not on the mesh keeps its builds, as it could not fetch the
  image from elsewhere.
- A build that already runs is not moved: its server may have lost only its connection to
  dokd. The time limit ends it.
- A build of a removed server starts again elsewhere. If it is older than a day it fails
  instead: an upgrade must not deploy code from long ago.

### Late deliveries

**DokForge asks the git host where the branch is**, rather than trust the order deliveries
come in. Payloads have no number to sort by, and their times are those of the commits.

A push is left out for a service if the branch is at another commit by now and the
service has a build of that one, or already had one of the pushed commit. A late push
that nothing was built from is still built: the newer one may have been skipped by its
commit message, and then nothing else would bring its changes.

Before a preview is made or updated, DokForge asks whether the pull request is still open,
and where it is.

If the host does not answer within the few seconds a delivery has, DokForge goes on as
before. A deploy too many is better than one that never comes.

## Consequences

- Every push asks the host one more question, and every pull request with previews on
  another.
- A build that took more than an hour before now fails. Its message says where to raise
  the limit.
- The limit cannot be set in `dokforge.toml` yet. Applying a file leaves it as it is.
- A push that is sent again on purpose builds only if it is the branch's newest. Deploy an
  older commit with `dok deploy --commit`.

# ADR-025: Cleaning up old images on servers

**Status:** Accepted

## Context

Every deploy pulls an image, and every build makes one. Docker keeps them
all, and BuildKit keeps its cache, until the disk fills and deploys fail.
The registry on each builder already keeps only the last 10 builds of each
service ([ADR-017](0017-registry.md)), but nothing cleaned the servers'
own image stores. Dokploy and Coolify both clean up on a schedule, and
users of both still report full disks, mostly from build cache.

## Decision

**Keep the last 3 deploys of each service.** slipd tells each server, in
its desired state, which images it must keep: the image each of its
services runs now, the newest deploy's (it may still be going out), and
the images of the last 3 deploys that succeeded, so a rollback never needs
a pull. It also tells the server which images it may delete at all: the
ones Slipway built (named `slipway.local/...`) and the ones some deploy
named. A trigger on the deploys table records every image a deploy names,
so an image stays known after its service is deleted.

The agent deletes an image only when it is not in the keep list, Slipway
knows it, no container (running or stopped) uses it, and it is at least an
hour old. Images Slipway never deployed, such as ones the user pulled by
hand or the proxy's and BuildKit's own, are left alone. Deletes are never
forced: an image Docker says is in use is skipped quietly.

**Daily, and when the disk is low.** The agent cleans up once a day (15
minutes after it starts, then 24 hours after the last cleanup, which it
keeps on disk across restarts), and also whenever Docker's disk passes 80%
full, at most once an hour.

**Cap the build cache at 20% of the disk.** BuildKit's own garbage
collector keeps its cache under 20% of the disk (`buildkitd.toml`,
`maxUsedSpace = "20%"`). Changing the cap recreates the BuildKit daemon but
keeps its cache volume.

**Show it, and clean up now.** Each server reports its last cleanup (when,
why, how many images and how much space they held alone, and any errors).
The server's card in the dashboard shows it with a "Clean up now" button,
and `slip nodes prune <node-id>` does the same from the shell
(`POST /api/v1/nodes/{id}/prune`). slipd waits up to 10 minutes for it.

## Consequences

- Disks stop filling with old images; a rollback to any of the last 3
  deploys is still instant.
- An image used only by a service on another server is deleted here, and
  pulled again if that service moves.
- The settings (3 deploys, daily, 80%, 20%) are fixed. They can become
  per-server settings when someone needs that.
- An agent older than this release ignores the image lists and answers the
  cleanup request with nothing; slipd says to upgrade it.

## Alternatives considered

- **`docker image prune -a` on a schedule.** It deletes every image no
  container uses, including the user's own and the previous deploy's, so
  rollbacks would pull again.
- **Keep images for some days instead of some deploys.** A service that
  deploys 30 times a day would keep hundreds of images; one that deploys
  monthly would lose its rollback target.
- **Prune from slipd over the Docker API.** slipd has no access to the
  servers' Docker; the agent already does everything on its server.

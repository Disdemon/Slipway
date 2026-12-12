# ADR-007: Builds from git

- **Status:** Accepted
- **Date:** 2026-12-09

## Context

The spec's first promise is that a `git push` deploys. ADR-006 made deploying
any image safe: health-gated, with rollback. This record covers where images
come from when a service is built from a git repository.

The spec wants builds kept off production servers unless the operator opts in,
and a built-in registry so any server can run what was built. That registry is
meant to be reached over the WireGuard mesh, which does not exist yet. The
choices made with the user for this slice:

- Builds run only on servers the operator marks as **builders**, with CPU and
  memory caps. The build runs on the server that runs the service, so the
  image never has to travel and no registry is needed yet.
- A push reaches Slipway through a **repository webhook** with a secret per
  service. An optional GitHub token gives commit statuses and private
  repositories. A GitHub App comes later.
- Only **Dockerfile** builds for now. Zero-config builds (detecting the
  language) and Compose follow in their own changes. Zero-config builds
  came with [ADR-018](0018-zero-config-builds.md).

## Decision

### Builders

`slip nodes builder <server> [--cpus N] [--memory SIZE]` marks a server as a
builder; `--off` unmarks it. A builder runs BuildKit (`moby/buildkit`, pinned)
as one container, `slipway-buildkit`, with its cache in the `slipway-buildkit`
volume. The container's CPU and memory limits cap every build on the server.
Without `--cpus` and `--memory` the caps are half the server's cores and half
its memory, as Docker reports them. BuildKit runs privileged, as it needs to,
and only on servers marked as builders. The agent removes the container when
the server stops being a builder and keeps the cache volume.

A server stops being a builder only once no service built from git is placed
on it.

### Services built from git

A service is built from git when it has a **git source**:

- the repository's `https://` URL;
- the branch, `main` by default;
- the Dockerfile's path, `Dockerfile` by default;
- the build context, a directory in the repository, the root by default.

The source is part of the service, not of its workload spec: the node needs the
image, not where it came from. Changing the source does not deploy anything; it
builds the branch, and the build deploys. A service built from git is placed
only on a builder. If none exists, the change is refused and says how to make
one. ([ADR-017](0017-registry.md) lets it run on any server, with its builds
on a builder.)

The service's image belongs to Slipway: the operator gives either `--image` or
`--git`, never both. Until its first build succeeds, the service has no image
and nothing runs. A service switched from an image to git keeps running the old
image until the first build succeeds.

### Builds

A **build** is numbered per service, like a deploy. It records:

- the commit, always a full SHA;
- the branch and what started it: the service being created or changed, a
  push, or the operator;
- its status: queued, running, succeeded, failed or canceled;
- the last 64 KiB of its log.

slipd resolves a branch to its commit itself, over git's smart HTTP protocol,
before queueing, so a build always knows the exact commit it builds. A service
has at most one build in flight: queueing one cancels the build before it.

The node's desired state lists its builds that are queued or running, with the
builder settings. The agent runs them one at a time, oldest first:

1. Start BuildKit if it is not running, and wait until it answers.
2. Run `buildctl` inside it, with the repository at the commit as the build
   context. BuildKit fetches the source itself; the agent needs no git.
3. Stream the image BuildKit produces straight into Docker (`docker load`).

The agent reports each build's status and log tail every two seconds. When a
build disappears from the desired state, because it was canceled, the agent
stops it.

A build that succeeds becomes a deploy: slipd sets the service's image to the
build's and makes a new deploy of the current spec. From there ADR-006 applies:
the new version takes traffic only after passing its health check, and a
failure rolls back to the last deploy that succeeded. A build that succeeds
after a newer one was queued does not deploy.

Built images are tagged `slipway.local/<project>-<service>:b<build>-<commit>`.
The tag is unique to the build and nothing else writes to `slipway.local`, so
the tag pins the image as a digest would, which ADR-006 asked for. A rollback
restores the older tag, and the image is still on the server. The agent never
pulls a `slipway.local` image: if it is missing, the deploy fails and says to
build again.

### Pushes and commit statuses

Each service built from git gets a webhook ID and a secret. The webhook URL is
`<public URL>/hooks/github/<id>`. The operator adds it to the repository with
content type JSON and the secret; `slip webhook <service>` prints both.

- A `push` to the service's branch, signed with the secret (HMAC-SHA256),
  queues a build of the pushed commit. A push that deletes the branch does
  nothing. A `ping` answers. Anything else is ignored.
- The webhook route is the only one served on `--hooks-addr`, so it can face
  the internet while the API stays on loopback. A wrong signature gets 401 and
  an unknown ID 404, with the same body.

With a GitHub token, slipd also sets a **commit status** named
`slipway/<project>/<service>`: pending while building, a failure if the build
fails, then success or failure for the deploy. The same token reads private
repositories: slipd uses it to resolve branches, and the agent fetches it for a
build through a separate call, `GetBuildSecrets`, so it is never written to the
node's cached desired state. The token is never returned by the API.
(ADR-035 extends the webhook, statuses and tokens to GitLab, Gitea, Forgejo
and Bitbucket.)

## Consequences

- One `slip run --git` and a webhook give the spec's push-to-deploy, with
  every build health-gated and rolled back like any other deploy.
- Builds are serialized per builder. A long build delays the next one on the
  same server, but never the reconcile loop: builds have their own.
- Builds share their server with the services on it. The caps bound them, but a
  build still competes for disk and I/O.
- If a service built from git moves to another builder, for example because its
  server was removed, its image is not there. The deploy fails until the
  service is built again (`slip deploy`). The registry, with the mesh, fixes
  this.
- Built images stay on the server: nothing prunes old builds yet.
- GitHub tokens and webhook secrets are stored in Postgres as they are. Secrets
  encryption comes with the spec's secrets work.
- The webhook listener speaks plain HTTP. Put it behind HTTPS until slipd
  serves its own certificates.

## Alternatives considered

- **Docker's own `/build` endpoint.** Docker includes BuildKit, but its API
  needs a client session for most of what we use, and it does not apply CPU or
  memory limits to BuildKit builds. A BuildKit container gives real caps, and
  its version is pinned.
- **The BuildKit Go client.** It would avoid running `buildctl` in the
  container, but it pulls in a large dependency tree. `buildctl` over Docker's
  exec API needs nothing new.
- **Cloning on the agent.** That needs git on every builder and handling
  credentials on disk. BuildKit already fetches git sources, with a token
  passed as a build secret.
- **A dedicated build server with the built-in registry now.** That is closer to
  the spec but needs a registry reachable from every server before the mesh
  exists. It comes with the mesh.
- **A GitHub App.** It gives repository picking and finer permissions, but
  needs the operator to create an app first. A webhook and a token work
  today.

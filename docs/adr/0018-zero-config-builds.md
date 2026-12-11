# ADR-018: Zero-config builds with Railpack

**Status:** Accepted

## Context

Services built from git ([ADR-007](0007-builds-from-git.md)) needed a
Dockerfile. The spec asks for zero-config detection too, Railpack-style, so a
repository with a `package.json`, `requirements.txt`, `go.mod` and so on
builds as it is. Builders already run BuildKit, and BuildKit fetches the
repository itself: the source never exists on the server outside it.

## Decision

**Railpack.** Railpack (MIT, from Railway) detects the language, writes a
build plan with `railpack prepare`, and builds the plan through its BuildKit
frontend. It covers Node, Python, Go, PHP, Ruby, Java, static sites and
more, and it is maintained, unlike Nixpacks. Writing our own detectors would
take longer and cover less. The CLI (v0.46.1) and the frontend image
(`ghcr.io/railwayapp/railpack-frontend:v0.46.1`) are pinned to the same
release; the CLI is downloaded by its published SHA-256.

**Which builder.** A git source has a `builder`: `dockerfile`, `railpack`, or
empty (auto), which builds the Dockerfile if the repository has one and uses
Railpack if not. A Dockerfile path other than the default means that
Dockerfile, so a missing one fails the build rather than turning into a
Railpack build. Changing the builder builds again, as any source change does.
`slip services create --builder` sets it; the dashboard shows it.

**Everything stays in BuildKit.** The frontend reads the source and the plan
from the client's disk, not from git, so a build that may use Railpack has a
prepare step first, run by `buildctl` in the BuildKit container:

1. A generated Dockerfile takes the repository at the commit as a named
   context (`context:src`), so BuildKit fetches it as before and the token
   still reaches only that host.
2. It looks for the Dockerfile; without one (or with `railpack`) it runs
   `railpack prepare --error-missing-start` on the source.
3. It exports the source and the plan into a work directory in the BuildKit
   container.

A Dockerfile build then runs as before, from git, so Dockerfile-specific
ignore files keep working. A Railpack build runs the frontend on the work
directory, with a cache key per service. The work directory is removed
after each build. BuildKit caches every step: the CLI is downloaded once
per builder, and a commit is planned once.

**PORT.** Railpack apps listen on `$PORT`, which Slipway does not set. The
agent adds `PORT=80` to the plan's variables unless the plan sets PORT, so
the image listens where a domain routes by default. A service variable
overrides it, for a domain routed to another port.

## Consequences

- A repository without a Dockerfile deploys with no setup. Railpack's own
  config (`railpack.json`, `RAILPACK_*` in the repository) shapes the build;
  service variables do not reach builds yet, as with Dockerfiles.
- An auto build fetches the source twice when it has a Dockerfile, once to
  look and once to build; the second fetch comes from BuildKit's git cache.
- Railpack needs network at prepare time (it may download mise) and pulls
  its builder and runtime images from GHCR.
- The CLI is published for amd64 and arm64; builders on other architectures
  build Dockerfiles only.
- Upgrading Railpack means changing the version and both checksums together.

## Alternatives considered

- **Nixpacks:** what Coolify and Dokploy use, but in maintenance mode.
- **Running `railpack build`:** it needs a BuildKit address and the Docker
  CLI, and cannot write the image tarball the agent loads.
- **Cloning on the server:** would put the source and the token outside
  BuildKit.
- **Setting PORT on every git service:** would restart them all and break
  Dockerfile apps that read PORT with another default.

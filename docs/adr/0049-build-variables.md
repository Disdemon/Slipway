# ADR-049: Build variables and build secrets

- **Status:** Accepted
- **Date:** 2026-12-13

## Context

Builds got no service variables (ADR-018). Frameworks that write values into
their output while building, such as a front end that inlines its API's
address, could not be configured, and a build that needs a credential, such
as a token for a private package registry, had no safe way to get one.

## Decision

**Each variable has a scope.** `runtime` (the default) reaches only the
containers, `build` reaches the build and the containers, `build-only`
reaches only the build. The scope is stored by name on the service
(`build_vars`), not in the workload spec, so the node never learns it and a
build-only value is never in a container's environment. Variables and
secrets have the same three scopes. Only a service built from git or
uploaded source can have them. A service changed to run an image keeps
them, so that a build-only value does not start reaching its containers.

A build variable's name is letters, digits and underscores, not starting
with a digit. `DOKFORGE_*` names are DokForge's. `BUILDKIT_*` names change how
BuildKit builds, and `GIT_AUTH_TOKEN` and `GIT_AUTH_HEADER` are its own
secrets for fetching repositories.

**A secret is a secret mount, never an argument.** A variable that is a
secret, or refers to one however far (`${{db.PASSWORD}}`), is handled as a
secret. Everything else is plain.

- A Dockerfile gets a plain variable as a build argument, for the `ARG` of
  the same name, and a secret as a BuildKit secret with the variable's name
  as its ID, for `RUN --mount=type=secret,id=NAME`.
- Railpack gets every variable as a secret, which is how it takes a build's
  environment: `railpack prepare --env NAME` to plan, and the frontend's
  secrets to build.

**Referenced secrets are masked too.** A variable made from a secret, such
as a database URL, is masked whole, and so is every secret it refers to,
however far: a build may print the password on its own. The builder is sent
those values to mask; the build is not given them by themselves.

**Old agents.** A builder's agent from before build variables ignores them
and builds without. Its report of success does not say the build had its
variables, so dokd fails that build and deploys nothing.

**Cache.** BuildKit does not key its cache on a secret's value, so a step
that read an old value would be reused. A Dockerfile build with secrets adds
a host name made from a MAC of them (`add-hosts`), which is part of each
`RUN` step's key and reveals nothing about them. A Railpack build passes a
MAC of all variables as `secrets-hash`, which its frontend takes for this.
Both MACs use the project's data key (ADR-027), so they cannot be used to
test guesses at a value. Changing any secret build variable reruns every
`RUN` step of a Dockerfile build, not only the steps that mount it.

**Values travel only to the build that needs them.** The builder fetches
them over its authenticated connection when the build starts, as it does the
git token; they are not in the desired state or the agent's cache. They
reach `buildctl` in its environment, not on a command line, except plain
Dockerfile arguments. The build log names what the build gets. The agent
masks secret values, and each line of a multi-line one, in the log and in
the failure message.

**A change to a build input rebuilds.** When a change alters what a
service's builds get (a value, a name or a scope, directly or through a
reference), DokForge builds again and deploys the result. It builds the
commit of the build under way, which was about to be deployed, or else of
the image the service runs: a variable must not deploy a newer commit that
failed, was canceled or was rolled back from. With no build under way, while
the latest deploy is a rollback someone made it builds nothing and says so,
in the answer to the change and the service's history. DokForge's own
rollback of a failed deploy does not count: the fix for what failed is often
a variable, and the image it restored is the one that gets built. A change that also alters the containers' variables
deploys at once with the current image, as before, and then builds. A
rollback itself queues no build.

**Pre-deploy commands (ADR-048).** A rebuilt image is a new rollout, so the
command runs before it takes traffic. It gets what the containers get, never
a build-only value. A variable that builds and containers both get deploys
twice, at once and after the build, and so runs the command twice.

**Copies.** Environments and previews copy the scopes. Secrets are not
copied (ADR-010), so a copy's build log says which names are marked for the
build and not set. A new environment builds its git services from the head
of their branch, and builds uploaded source again when the service has
build variables, so the image holds the copy's values. A preview builds the
services of the pull request's repository, and builds them again when their
inputs change.

**In files.** `dokforge.toml` (ADR-020) lists names in `build_env` (build and
runtime) and `build_only`. With neither key, a service keeps its scopes;
with either, the two replace them. A Compose file's (ADR-019) `build.args`
become build variables, and its `build.secrets` whose top-level secret comes
from `environment` become build-only secrets to set after the first apply.
Secrets from files are warned about and not imported. `dok eject` writes
both back.

## Consequences

- A plain build variable shows in the image's history, as any Docker build
  argument does. Anything private should be a secret.
- A secret stays out of the image only if the build does not write it there.
  A front end that inlines a value publishes it, whatever its scope.
- Railpack exposes a build's variables to every step of the build. The
  `RAILPACK_*` command variables are also written into its build plan, so
  they are no place for a secret.
- A rollback runs an earlier image, with the values that image was built
  with.
- Values are masked as written. A build that prints one encoded, split or
  transformed shows it.
- A build with variables on an agent that has not been upgraded fails.
  Upgrades reach agents from dokd (ADR-029).
- A preview runs the base's image for a service it does not build, with the
  values that image was built with. A service left out by watch paths is built
  all the same if the preview's values differ (ADR-050).

## Alternatives considered

- **Every variable reaches every build:** simplest, and what frameworks
  expect, but it puts database passwords and runtime keys into builds that
  have no use for them, and a plain `ARG` would record them in the image.
- **A separate list of build variables:** two places to set and rotate the
  same value.
- **Secrets as build arguments:** they stay in the image's history.
- **Waiting for the next push to build:** a changed value would look applied
  in the dashboard while the running image still had the old one.
- **Hashing secret values without a key for the cache:** a short secret
  could be guessed from the hash in the builder's records.

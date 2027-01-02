# ADR-017: Built-in image registry

**Status:** Accepted. [ADR-111](0111-metadata-and-registry-writes.md) splits the
registry in two: the port described here only reads, and the builder writes to another.

## Context

Images built from git ([ADR-007](0007-builds-from-git.md)) lived only in the
Docker of the builder that made them. So a service built from git had to run
on a builder, and one that moved to another server failed with "built on
another one" until it was built again. The spec asks for builds on a separate
build node with a built-in registry. With the mesh
([ADR-016](0016-mesh.md)) every server can now reach every other one
privately, which is what a registry needs.

## Decision

**A registry on each builder.** A builder runs `registry:3` (pinned) as
`dokforge-registry`, on the host network, listening only on its mesh address,
port 5443. Its images stay in the `dokforge-registry` volume, on the builder's
disk. A server that stops being a builder removes the container and keeps the
volume.

**Certificates, both ways.** The builder makes a key and has dokd sign a
server certificate for its mesh address (`IssueRegistryCertificate`, only for
builders on the mesh); the key never leaves the builder. The certificate is
renewed 30 days before it expires, or when the address changes. The registry
accepts only clients with a certificate from the cluster CA, so only the
cluster's servers can push or pull. For each registry it uses, the agent
writes the cluster CA and the node's own certificate and key into Docker's
`/etc/docker/certs.d/<address>/`, which Docker reads at each pull and push:
no change to Docker's configuration and no restart. The firewall lets the
registry port in only through the tunnel and from the server itself, and
lets in, from the tunnel, the replies to a server's own connections, which
pulls are the first of.

**Builds and pulls.** After a build loads its image into the builder's Docker,
the agent pushes it to the registry as `<address>/<project>-<service>:<tag>`,
the same tag as `dokforge.local/...`; a failed push fails the build. A build
records the builder it ran on. In each server's desired state, a workload whose
image DokForge built names the registry to pull it from. A server that lacks the
image pulls it from there and tags it with its `dokforge.local` name, so specs
and rollbacks do not change.

**Placement.** A service built from git now runs on any server, chosen like
any other service. Its builds go to a builder: its own server if that is one,
or else the builder with the fewest builds waiting. DokForge still needs at
least one builder for a service built from git. A server stops being a
builder only when it has no builds in progress.

**Retention.** Each registry keeps the 10 newest builds of each service, and
any older image a service still uses. Once an hour, when no build is running,
the builder deletes the others and runs the registry's garbage collection.
Rollback reaches back as far as the images kept.

## Consequences

- Services built from git run on any server, so a builder can be a separate
  machine, as the spec intends.
- Rollback to a build past the newest 10 fails if the image has left the
  servers; build it again.
- If a builder is lost, its images go with it. Services keep running from the
  copies on their servers; a server that needs an image it does not have fails
  the deploy until the service is built again.
- Servers off the mesh (`DOK_AGENT_MESH=off`) cannot pull; a service built on
  another server cannot run on them.
- Images pulled onto servers are not pruned yet; neither are the builder's own
  copies in Docker.

## Alternatives considered

- **A registry in dokd.** It puts image traffic through the control plane and
  its server's disk, and dokd's outage would stop deploys.
- **Copying images with `docker save` and `docker load` between agents.** No
  registry to run, but every deploy moves the whole image instead of the
  layers that changed.
- **Plain HTTP with `insecure-registries`.** Needs a change to Docker's
  configuration and a restart on every server, and anything on the mesh
  could pull.
- **S3 storage.** Images would outlive the builder, but pulls get slower and
  it needs S3 set up first. The registry's storage can move there later.

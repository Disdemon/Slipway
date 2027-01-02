# ADR-071: Sign-ins for private images

- **Status:** Accepted
- **Date:** 2026-12-23

## Context

Servers pulled every image as anyone. An image that is private, on GitHub,
Docker Hub, GitLab or a registry of one's own, could not run on DokForge, nor
could a build start from one. Images DokForge builds were never affected: they
come from the builder's own registry over the mesh (ADR-017).

## Decision

**Saved once, for everybody.** An admin signs in to a registry in Settings →
Registries, or with `dok registry login`. No service has a setting for it: a
sign-in is used for every image its address covers. So a Compose file, a
template, a cron job, a move or a deploy link needs nothing more either.

**By address, the longest wins.** The address is a registry (`ghcr.io`) or a
part of one (`ghcr.io/acme`). Of several that cover an image, the longest is
used, so two accounts on one registry work side by side. Signing in again to
the same address replaces the password.

**Checked first.** DokForge signs in to the registry before it saves anything,
over https only. A refused password is not saved. A registry only the servers
reach cannot be checked, and is saved only when asked to in so many words.

**Sealed, and never shown again.** The password is sealed like the other
secrets (ADR-027). The API, the audit log and the logs of dokd and the agents
name the address and the user, never the password.

**Each server gets what it needs.** A server's desired state carries the
sign-ins that its own services' images use, and no others. They are not part
of any service's spec: a new password deploys nothing.

**Builds sign in by registry.** Only a build itself knows what it starts from,
so a build fetches the sign-ins of all registries, as it fetches its variables:
for a build of its own only, when it starts. BuildKit knows one sign-in for
each registry. That is the one for the whole registry; without one, the one that
names the owner of the repository being built; else the first by address. It is
given to `buildctl` alone, in a file in memory that is removed after the build.
The build's own commands do not see it, and the build log masks the password.

**An old password does not stop a public image.** If the registry refuses the
sign-in, a server and a deploy link ask once more as anyone. A build cannot, and
fails.

**The error says what to do.** A pull the registry refuses says whether there
was a sign-in, whose, and where to save one. Registries do not tell a private
image from one that does not exist, so it asks to check the name too.

**Older agents** ignore the sign-ins and pull as anyone, as before. The
dashboard and `dok registry` name the servers that have one.

## Consequences

- Whoever may deploy can run any image that a sign-in reaches, in any project,
  and read what is in it. The dashboard says so. Use an account that reads only
  what DokForge should run.
- A server that runs builds can ask for every sign-in while it has a build.
- An image that is already on a server starts there without a sign-in, as
  Docker does.
- Registries whose passwords expire within hours do not work, such as Amazon
  ECR, whose passwords last 12: DokForge says so rather than save one. Neither
  do registries without https.
- When a token expires nobody is warned. The next pull that needs it fails and
  says so.

## Alternatives considered

- **A user name and password on each service.** The same token would be pasted
  many times and replaced in as many places.
- **Per project.** It would keep teams on one server apart, but images already on
  a server are shared by all its containers anyway. It can be added as a limit
  on a sign-in if someone needs it.
- **`docker login` on each server.** It leaves the password in a file on every
  server, has to be repeated on each new one, and Docker's API, which the agent
  uses, does not read that file.

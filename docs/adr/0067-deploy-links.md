# ADR-067: Links that deploy a service

- **Status:** Accepted
- **Date:** 2026-12-23

## Context

A service built from git deploys on every push. One that runs a ready-made
image, or whose code is built and tested elsewhere, had nothing to tell Slipway
that there is a new version, short of an API token that can do everything its
owner can.

Deploying such an image again did not help either. A server uses the copy of an
image it has, so `app:latest` stayed the version it first pulled. And nothing
recorded which version that was, so a rollback to an earlier deploy of the same
tag ran the same image again.

## Decision

**A service can have one deploy link**, `/hooks/deploy/<id>/<secret>`, made when
someone asks for it. A POST to it deploys that service and can do nothing else:

- built from git: the newest commit of its branch, without waiting for CI, as
  when someone presses Deploy;
- running an image: the version its tag names now, or with `?tag=`, another tag
  of the same image. Never another image.

Databases have none: Slipway picks their image.

**Only a POST deploys.** Chat apps, mail scanners and browsers open links they
see. Anything else gets an answer that says how to use the link.

**The secret is in the address**, because many tools can call an address and
nothing more. It is sealed like other secrets, developers can see it again, and
replacing or deleting the link stops the old one at once. Copies of a service or
environment do not get it. A link works a few times in a row and then once every
10 seconds. Each use is in the audit log and names the link in the activity.

**Slipway looks up the exact version of an image.** It asks the registry which
digest the tag names, and the deploy keeps it next to the image: the service
still says `app:latest`, the server runs `app:latest@sha256:…`. So:

- the server pulls it if it does not have it, and older agents need no change;
- every replica runs the same version;
- a rollback brings back the version that ran, not only the tag;
- copying an image between environments copies the version that was tried.

The version stays until the next lookup, or until the image is changed. **Get
the newest version** in the dashboard and `slip redeploy --newest` do the same
lookup by hand. A plain redeploy does not: it is also how people restart a
service, and that must not depend on a registry.

If the registry cannot be asked, deploying the same tag again fails and says
so: it would claim to be newer and not be. Another tag is deployed anyway, since
the server has to pull it, perhaps from a registry only it reaches.

## Consequences

- Private images are looked up without a sign-in, which is also how servers pull
  them today: neither works until Slipway keeps registry credentials.
- slipd makes HTTPS requests to registries named by developers. It refuses
  addresses of its own machine and link-local ones, where clouds keep
  credentials, and never repeats what the other side answered.
- Whoever sees the address, such as in a proxy's log, can deploy the service.
  They cannot change what it is.

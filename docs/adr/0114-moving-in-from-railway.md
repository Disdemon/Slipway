# ADR-114: Moving in from Railway

**Status:** Accepted

## Context

[ADR-104](0104-moving-in.md) reads Dokploy and Coolify servers. People who leave a hosted
platform for their own server have the same work ahead of them, and Railway has an API that
tells its owner nearly everything.

It is a GraphQL API. What we know of it comes from its documentation, and from the schema
and source of Railway's own open command line tool in December 2026. Every query is valid
against that schema. It has not been tried with a real account yet.

## Decision

**It is a third reader for the same model.** `internal/movein/railway.go` makes the same
projects, environments and items, so choosing, making, copying and switching stay as they
are. What differs:

- **Only queries, never a mutation.** GraphQL sends both with POST, so the rule of ADR-104
  that only GET goes out does not hold here. The tests refuse anything but a query.
- **An account or workspace token**, sent to Railway's one address. A project token sees one
  environment, so it is refused with those words.
- **Few requests.** The smallest plan allows a hundred an hour. The variables of ten services
  go into one request, and two requests run at a time.
- **Variables are read twice**, with their references and with what they come down to. A
  reference becomes DokForge's own where the other end comes along. If it does not, the value
  is used as it was, so an app still reaches the bucket or the database at Railway.
- **References go by ID until the end**, because names here are settled only once everything
  is read, and what comes along only when somebody chose it.
- **A public address in a reference stays the one at Railway**, with a note. The new one is
  not known before the app exists.
- **Sealed variables are left out and listed.** Railway gives their names and no values. A
  variable that refers to a sealed one is listed too.
- **A service with a schedule** starts, works and ends there. Here it is an app that runs once
  and only prints a line, with a cron job for the command. It must not do its work at the
  moment it is moved in.
- **Its databases** are recognised by their images and become DokForge's, with the version of
  the tag. The variables apps refer to, such as `PGHOST`, are kept. The parts of a cluster
  other than the first are left out, and references to its proxy lead to the database.
- **The start command replaces the image's entrypoint** through a shell. When DokForge may build
  with Railpack, it is given to Railpack as well.

**Two items that refer to each other's private name** now both come along, from any
platform: when nothing else is left, that name is written out instead of referred to.

## Consequences

- Some settings, such as limits, replicas by region and which service leads a cluster, are
  only in a part of the API that is described nowhere. Without it they are missing, and the
  rest still works.
- The settings of a `railway.json` in the repository are taken from the last deploy where
  they can be found, and the guide says to compare.
- Files in volumes, buckets, functions and uploaded code stay behind.
- A change of Railway's API breaks the reading of it, with a message, before anything is made.

## Alternatives considered

- **Reading its config files from the repository** would need DokForge to follow a format that
  Railway is replacing.
- **Moving the buckets too.** Copying files between two S3 servers is worth having for itself,
  and it is a separate piece of work.

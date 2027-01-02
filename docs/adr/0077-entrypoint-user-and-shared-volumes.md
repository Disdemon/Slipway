# ADR-077: Entrypoint, user and shared volumes

- **Status:** Accepted
- **Date:** 2026-12-23

## Context

Many well-known apps could not run on DokForge, though their Compose files are
plain. They set an `entrypoint` or a `user`, or two of their services mount
one volume: a web server and its worker, with the uploads. Compose files that
did got a warning, and the importers of the catalogue left the app out.

Volumes were already shared by name within an environment (ADR-019), but
nothing kept the services on one server. On two servers each had an empty
volume of that name, and nobody was told.

## Decision

**Entrypoint and user** are settings of a service like its command: in the
API, the dashboard, `dok run`, `dokforge.toml`, Compose files, exports and
eject. They mean what they mean to Docker: with an entrypoint of its own, a
service does not get the image's command.

Pre-deploy commands and cron jobs run as the same user, and through the same
entrypoint, which often sets up what the app needs. An entrypoint that is a
script of its own, `sh -c '...'`, would run the app instead of the command, so
there the image's is used.

An agent says that it knows both. `dokd` gives no new version that has either
to one that does not, as for config files: the app would start as another user,
which can leave files behind that it cannot read later.

**Services that share a volume run on one server.** The first is placed as
always, and the next goes where it is. A service without files of its own moves
there when it starts to share. DokForge refuses, and says why, when:

- it is pinned to another server;
- it already keeps other files on another server: moving those is a step of its
  own.

Only a volume that is new to a service is checked. Services that were apart
before this keep working and can be changed. A database's volume is its own,
whatever its name. Moving a service that shares files is still refused.

**A restore, and a backup that stops the app, stop every service that mounts
the volume.** The agent asks Docker which those are, so that nothing writes
while the files are replaced, and starts them again after.

**The catalogue.** The importers now carry these over, and also:

- turn a folder beside the file, which starts empty, into a volume;
- replace a database password written into the file with one DokForge makes;
- pin the floating tags of the first collection too;
- let a shell read a generated value from a variable when it is in a command.

That adds 63 apps, 610 in all. Of what is left out, the largest group needs a
service that runs once and stops.

## Consequences

- An app in parts that share files does not spread over servers.
- The converted apps are still not deploy-tested, and the dashboard says so.
- An app whose image is for x86 only is now in the catalogue. On an ARM server
  its deploy fails with Docker's message.

## Alternatives considered

- **A network file system**, so that they could be on any server. It is slow
  for databases and small files, and one more thing to run and back up.
- **Only a warning**, as before. People find out when a file is missing.

# ADR-056: Config files

- **Status:** Accepted
- **Date:** 2026-12-22

## Context

Many images are configured by a file rather than by variables: a web server's
configuration, a `config.yml`, a certificate. Without a way to add one, people
build an image of their own to hold it, or write it into a volume through a
shell, where nothing records it and a second environment does not get it.

## Decision

**A service has a list of files**, part of its spec: the path of each in the
container, and the name of the variable that holds its content. The content is
a variable or a secret of the service like any other. What variables have, it
has too: secrets are encrypted at rest and shown to nobody who may not reveal
them, a rollback restores a plain file's content, `${{service.KEY}}` is
resolved, and copied environments get plain files but not secret ones. A
second store would need all of that again.

**The app does not get that variable.** It would only be noise, and Linux
limits a variable's size to less than some files need. The dashboard shows
files on their own, not among the variables.

**The agent writes the files between creating a container and starting it**,
through Docker's archive API. A container that does not get all its files is
removed, never started, so the old version goes on serving. Pre-deploy
commands and cron runs get the same files. A bind mount from the server would
leave secrets on its disk and tie them to the container's life. Files are
readable by everyone in the container, as the user the app runs as is not
known; directories that do not exist are made.

**New content is a new deploy**, since the variables are part of the hash that
names a workload's containers.

**An agent too old to write files gets no version that has some.** Agents say
in their desired-state request that they can. The deploy fails with a message
to upgrade the server, as for pre-deploy commands (ADR-048), rather than
starting the app without its configuration.

**A Compose file brings its files along** (ADR-019): `configs`, and bind mounts
of single text files beside a Compose file in a git repository. Each apply
reads them again. Folders, and files elsewhere on the server, are still left
out with a warning.

## Limits

- Text only, at most 32 files and 512 KiB together, as agents get them within
  their desired state.
- A file in a kept folder is written to the volume, over what the app may have
  changed there, each time a new container is made. Restarting one keeps it.
- A file whose secret is not set, as in a copied environment, fails the deploy
  with the name of what to set.
- Databases DokForge runs take none.

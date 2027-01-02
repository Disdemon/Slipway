# ADR-131: Data outlives what it was made for

- **Status:** Accepted
- **Date:** 2026-12-31

## Context

A server, a database and a version all end at some point. Their files do not have to end
with them, and it has to be somebody's choice when they do. We went through everything that
ends or moves and found places where files were lost, or given to somebody else, without
anyone having said so:

- Removing a server that DokForge had made destroyed it after 15 minutes, with the databases
  that were on it. ADR-044 said services move first. Those with files never do.
- After a move to another server, the button to go back to the old version of a database
  started that version there, on an empty folder.
- A server that was removed and joined again ran the old containers and the new ones on the
  same files.
- A database made again under the name of a deleted one got its files, but not its
  passwords, and never started.

Beside these, DokForge forgot things when it stopped at the wrong moment: a server it was
renting, a password it had just set, an upgrade it was undoing, the addresses of the apps.

## Decision

### Files go only when somebody named them

**Removing a server is refused while files are only there.** The refusal names the services,
and each has to be named back to go on: one that came in the meantime is not covered. Only
the files that count are in the way: those of services that run there, and a copy left by a
move that may have what is nowhere else. A lost server can be removed the same way.

**Time destroys only an empty server.** The 15 minutes of ADR-044 hold for a server without
files. One with files is destroyed only after somebody named them.

### A new database gets new files

**A volume name is used once.** A new database, and the copy of an upgrade, take a name that
no service in the project has ever used: `db-data`, then `db-data-2`. The names used are
kept after the service is gone. Applying `dokforge.toml` or a Compose file goes the same way.

**A deleted database can be had back.** Its settings, its sealed passwords and the name of
its volume are kept, and offered when a database is made. Only one that ran once is kept.
Previews delete their files, so there is nothing to keep.

**A service can need its files.** A database that is made on files that were there before
says so to the agent (`needs_volume`), which then refuses to start on an empty volume. This
holds until it has run once.

### Old data stays where it is

**Going back to an old version needs its server.** It is refused, and not offered, while the
database runs elsewhere. The agent checks too.

### One server, one set of containers

**A removed server can join again.** `install.sh` asks the control plane whether it still
knows the server. If not, the server joins as a new one. The agent then removes the
containers of what it was before, and never starts one on a volume that another DokForge
container still uses. Files are left alone.

### Written down before it is done

- A rented server is written down before the provider is asked for it, and marked there, so
  that one whose answer was lost is found again.
- A new database password is written down, sealed, before the database is told.
- Undoing an upgrade is tried again until it works. Meanwhile the service can be changed or
  deleted, so nobody is stuck.
- The addresses of the apps are kept in the database. An agent that has just started says
  nothing about its apps until it has looked.
- DNS records are compared with what Cloudflare has every 5 minutes. A deleted one is made
  again. A changed one is somebody's wish: it stays, and the domain says so.

## Consequences

- Removing a server with a database on it takes one more step, also for a script that uses
  the API or the command line.
- Volumes of deleted databases add up on the disk. They did before, but were used again.
- The names used so far are filled in from the services there are and from the audit log.
  A volume of a service deleted before the log began is not known, so a new database of that
  name would still find it, as before.
- Files of other services than databases are found again by name, as before: for an app's
  uploads that is what people expect, and no password is in the way.

## Alternatives considered

- **Moving the files of a server that is removed:** a move stops the service and can fail, so
  it stays something a person starts and can watch.
- **Giving the old files to the new database, with the old passwords:** what people who
  delete a database and make it again want is as often an empty one. Nothing should decide
  that without asking.
- **Deleting the files with the database:** it cannot be taken back, and everybody deletes
  the wrong one once.
- **Changing a record back at Cloudflare:** whoever changed it by hand had a reason, and two
  sides that keep changing it back help nobody.

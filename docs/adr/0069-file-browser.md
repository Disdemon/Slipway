# ADR-069: Looking at and changing an app's files

- **Status:** Accepted
- **Date:** 2026-12-23

## Context

To see whether an upload arrived, correct a line in a configuration file, or
put a file into a volume, people had to open a shell and know its commands.
Getting a file out of a container, or into one, took SSH to the server.

## Decision

**An app has a Files tab**: its folders, a text editor, uploads, downloads
(a folder as a `.tar.gz`), new folders, renaming, moving and deleting. It
opens in the app's first volume, where the files people care about are.
Databases have none: their files are theirs alone, and ADR-061 shows what is
in them.

**Short shell scripts in the container do the work**, through the same path as
the shell (ADR-032). They need only `sh`, `stat`, `head` and the like, and run
with GNU's tools and BusyBox's. Agents need no update. Whatever the app's user
may not see or change, the tab may not either. An image without a shell says
so.

**A path is never part of a script.** Scripts are fixed text and get paths as
arguments, so a file called `$(reboot)` is only a file with an odd name. Lists
are separated by a byte no name can hold.

**A file is replaced only when all of it has arrived.** What is sent goes to a
temporary file first, and its length is checked. Then it is copied into the
old one, which keeps its owner, its mode and any links to it. If that last
step fails, the message says where the whole new text is.

**Nobody's change is lost without a word.** Saving says which version the text
was made from, by size and time. If the file has changed since, the save is
refused, and the person chooses. An upload does not replace a file until it is
allowed to. Text that is not saved yet stays when you look at another tab.

**Volumes, and the folders that hold them, stay.** They cannot be moved or
deleted, and neither can the container's main folders, such as `/etc`. This is
checked in the container, after following links.

**The tab says what outlives a deploy.** Outside a volume, the next deploy
starts from the image again, so every such folder and file says that. A file
DokForge writes from a variable says where to change it instead.

**Developers and up may use it**, as they may open a shell. The audit log has
who opened, downloaded or changed which file, never what is in it.

## Consequences

- Text up to 1 MiB can be edited, and files up to 256 MiB uploaded. A folder
  lists 2,000 entries. There is no search.
- A change within the same second that leaves the size as it was is not
  noticed when saving.
- With several copies of an app, the tab shows the first one's files.
- The app must be running. Files of one that does not start cannot be seen.
- Each look starts a command in the container, so nothing refreshes by itself.

## Alternatives considered

- **Docker's own copy commands.** They read a stopped container too, but need
  a new agent on every server, act as root whatever the app's user is, and
  still list nothing.
- **A small file server in a container next to the app.** It sees volumes but
  not the rest, and runs all the time for something used now and then.
- **SFTP.** People would need a key, an open port and a program for it.

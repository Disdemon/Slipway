# ADR-136: An app's own folders on the server become volumes

- **Status:** Accepted
- **Date:** 2027-01-01
- **Amends:** [ADR-019](0019-compose.md), [ADR-104](0104-moving-in.md)

## Context

Many Compose files keep an app's data in a folder of the server: `./data:/app/data`. Dokploy and
Coolify offer the same for any app. DokForge gives no app a folder of the server, as an app has to be
able to run on another one. So such a folder was left out, with a warning.

The app then started all the same, and wrote to its container. At the next deploy that container
was replaced, and what people had saved was gone. The warning was read by few, and only on the day
of the move. On the same server as Dokploy, **Copy files** did not copy these folders either, as
nothing here could take them.

## Decision

**A folder that belongs to one app becomes a volume**, named after the folder. The warning stays and
says so, with the folder's place on the server, and that the volume is empty.

**The server's own stay out:** Docker's socket, `/etc`, `/proc`, `/var/log`, the time zone and the
like, and places in the container where a volume would hide the image's programs. So does a single
file. Nobody can look at the server when a file is read, so a name with an ending counts as a file.

**From a repository, a folder beside the Compose file** is most likely part of the repository, such
as `./nginx`. A volume would hide it, and never show a newer version. It becomes a volume only if its
name says that an app fills it: `data`, `storage`, `uploads`, `media`, `backups`.

**An app that is there already stays as it is.** It has run without the folder, maybe in several
copies, which cannot share a volume. Only the warning goes on telling what is missing.

**Moving in on the same server copies them** like volumes. The agent looks first: if it is a single
file after all, it leaves that one out, says so, and copies the rest.

## Consequences

- What an app saves survives a deploy, and can be backed up.
- An app that shares a folder with another app, or with a program on the server, gets a volume of
  its own. The warning names the folder, so it can be noticed.
- A wrong guess makes an empty volume where a file should be, and the app says at its start that it
  cannot read it. Before, it found nothing there either.
- A volume ties the app to one server and to one copy of it, as every volume does.

## Alternatives considered

- **Mounting the folder itself.** The app could then run on that one server only, could read whatever
  the file names, and at a move two apps would write to one folder.
- **Refusing the file.** Most of these apps work well here with a volume.
- **Asking for each folder.** It is one more question for each app, and the answer is nearly always
  the same.

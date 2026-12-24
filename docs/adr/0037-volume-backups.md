# ADR-037: Volume backups

**Status:** Accepted. [ADR-090](0090-restic-volume-backups.md) replaces how new
backups are stored, copied and restored; what follows still holds for those made
before it and on servers with an older agent.

## Context

Slipway backs up the databases it runs (ADR-012), but much of an app's data
lives elsewhere: uploads in a volume, a SQLite file, a Ghost or WordPress
content folder, the data of a self-hosted tool from a template (ADR-027).
Those were not backed up at all; losing the server lost them.

- **Railway** backs up volumes as snapshots of the disk, on a schedule,
  and restores into the same volume.
- **Coolify** backs up databases only; volumes are left to the user.
- **Dokploy** backs up volumes to S3 as archives, on a schedule per
  volume, and can stop the app meanwhile.

## Decision

**Per service.** A service that is not a database and has volumes gets
backups like a database's: all of its volumes in one archive, on one
schedule (hourly, daily or weekly, keeping the last 7 by default, or only
when asked). The setting is `services.volume_backup`
(`{schedule, keep, stop}`), set with
`PUT .../services/{name}/volume-backup` (developers and up),
`slip backups schedule`, or the service's **Backups** tab. A database's
volumes are not copied: its backups stay logical dumps.

**Same pipeline as databases.** Volume backups are rows in the same
`backups` table with engine `volumes`, numbered with the service's other
backups, queued by the same sweep, retried and failed the same way, and
listed, downloaded and restored through the same routes. Each is a
`.tar.gz` in the same bucket and prefix, with a folder per volume, which
any machine can unpack. Like database backups they are not encrypted by
Slipway: use the bucket's server-side encryption. A copied environment or
preview does not inherit the schedule, and a preview cannot have one.

**Copied live, or stopped on request.** By default the files are copied
while the service runs, as most apps keep their files consistent on disk.
For files that must not change mid-copy, such as SQLite databases, the
service's "stop during backup" setting stops its container for the copy
and starts it as soon as the archive is made, before the upload.

**How the node copies.** The agent creates a helper container from
`alpine:3.22` (the image builds already use) with each volume mounted
read-only under `/volumes/<name>`, never starts it, and reads the files
out with Docker's archive API. It renames the entries to `<volume>/…`,
keeps owners as numbers only, gzips them to a file under its data
directory and uploads it with the URL slipd signs, as for a dump.

**Restore replaces, after a safety backup.** Restoring a volume backup
first queues a backup of what is in the volumes now (trigger
`before-restore`), and the restore waits for it (`after_number`). If that
backup fails, the restore fails without touching anything. Then the agent
downloads the archive, checks that every entry stays inside a volume the
service still has, stops the service, and runs the helper with the volumes
mounted read-write: it empties each volume in the archive and unpacks it
as root, which keeps owners, modes and links. The service starts again
whether or not the unpack worked. A restore can be undone by restoring the
safety backup.

**The reconciler leaves a held service alone.** While a backup or restore
holds a service stopped, the agent's reconciler reports it as stopped with
the reason and does not start it again (`reconcile.Pauses`, shared by the
backup runner and the reconciler).

## Consequences

- Uploads, SQLite files and the data of template apps survive losing the
  server, with the same schedule, retention, download and restore as
  databases.
- A restore always keeps a way back, at the cost of one more archive in the
  bucket. Safety backups are not counted in or removed by retention.
- Like dumps, an archive is held on the node's disk while it is uploaded or
  restored, and uploaded with one PUT, so a backup is limited to 5 GiB and
  needs that much free disk.
- A live copy of files being written can catch a half-written file; the
  stop option trades a short outage for a consistent copy.
- The helper container image must be pullable on the node, once.
- `slipway.toml` and `slip eject` do not carry volume backup settings yet.
- The copy and restore were tested against real Docker volumes in CI
  (owners, modes, hard and symbolic links, files added since), against a
  fake Docker for the order of steps, and not against a real bucket.

## Alternatives considered

- **Per volume schedules.** More knobs; a service's volumes belong
  together, and restoring them at different points in time rarely makes
  sense.
- **Running `tar` in the service's own container.** Needs `tar` in every
  image, runs as the app's user, and does not work while it is stopped.
- **Disk snapshots (LVM, ZFS).** Consistent and fast, but need a
  particular file system on every server.
- **Restoring next to the data, or merging.** Leaves the service to be
  pointed at the copy by hand, or mixes old and new files; a safety backup
  then a clean replace keeps a restore simple and reversible.
- **Encrypting with Slipway's keys.** An archive would then need Slipway to
  open; database backups are plain too, and the bucket can encrypt both.

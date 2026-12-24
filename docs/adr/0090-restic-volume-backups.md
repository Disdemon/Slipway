# ADR-090: Volume backups with restic

- **Status:** Accepted
- **Date:** 2026-12-24

## Context

A volume backup (ADR-037) is one `.tar.gz` a run: every run sends everything,
needs free disk for the whole archive, stops at 5 GiB, and is not encrypted.
ADR-088 named restic for this, if servers need not hold the storage's keys.

## Decision

New volume backups are snapshots in a restic repository (0.20.0, BSD-2), one
per service. Backups made before stay as they are. Database backups do not
change.

**A server never holds the storage's keys.** For the length of one job the
agent serves restic's REST protocol on a unix socket in a directory of its own
(0700), and mounts only that into the restic container, which has no network.
For each object the agent asks slipd over its mTLS connection (`BackupObject`).
slipd answers a read or an upload with a presigned URL for that one object, good
for 15 minutes, so the data goes between the server and the bucket. It looks,
lists and deletes itself, and on every request checks:

- the server has that job and it is queued or running;
- the type is one of a repository's, and the name is 64 hex digits (config has
  none). slipd builds the key, so it cannot leave the service's repository;
- what is there is never written over;
- locks can be removed by any job; data and indexes only by a backup slipd
  gave snapshots to forget; a snapshot only if it is one of those, or one the
  job made itself. A restore writes and removes nothing but locks, and a
  download only reads.

**Layout.** restic's own S3 layout under `<prefix>restic/<service id>-<random>/`,
so `restic -r s3:…` with the bucket's keys and the password opens it without
Slipway. The random part is new with each password.

**Password.** 32 random bytes, made by slipd with the first backup, sealed in
Postgres with the settings key (ADR-027), so key rotation and the control-plane
backup cover it. Its row is not tied to the service: deleting a service or an
environment keeps the objects, as it keeps archives, and they stay openable.
It reaches a server only in answer to a call about its own job, and restic only
in the environment of each command run in the container, not in the container's
settings. Admins can see it (audited). When a repository is new
and the control-plane backup is on, slipd backs itself up right after the first
volume backup, not the next night. When it is off, the Backups tab says that only
the password opens the backups.

**Backup.** `restic init` if there is no repository, then a backup of
`/volumes` with the volumes mounted read-only. With "stop during backup" a
first pass runs while the service does, then the service stops for a second
pass, and the first snapshot is forgotten. A file that disappears during a live
copy is noted; any other file that cannot be read fails the backup. Once a week
the job also runs `restic check`.

**Restore.** The service stops and `restic restore --delete` puts the volumes
that both the snapshot and the service have back. The safety backup stays.

**Retention.** A scheduled backup is told which snapshots it makes too many and
runs `forget --prune` after it succeeds. A record goes when its snapshot is
gone. A failed prune is noted and tried again.

**Download.** The server makes a `.tar.gz` with `restic dump` and streams it
through slipd (`SendDump`) to whoever asked.

**Older agents** say nothing about restic when they connect, and keep making
whole archives. A restic backup cannot be restored on them.

## Consequences

- Only what changed is sent, encrypted; no 5 GiB limit and no temporary copy.
- The service is stopped for the whole of a restore, the download included.
  restic reads only what differs from the files already there.
- The server keeps a restic cache per service in its data directory, removed
  when the service has left.
- Losing slipd's database and its backup loses the password, unless an admin
  kept a copy.
- After the control plane is restored from a backup older than a service's
  first restic backup, slipd does not know that repository. It starts another
  beside it, and the old one stays until someone deletes it.
- A restore writes into the live volumes. One that is cut off leaves them partly
  restored, and says so; the safety backup made just before is what undoes it.
- A job that is cut off can leave a snapshot no record names. Retention does not
  remove it, as slipd only forgets what it knows.
- A download needs the service's server to be connected.
- Every object is one call to slipd. A very large repository is listed in one
  answer, limited to 64 MiB (about 700,000 objects).
- A compromised server can reach the repositories of the backups it is running
  at that moment, and, in one that forgets, delete that repository's data.
- Slipway removes restic's locks when a job starts, as it runs one job of a
  service at a time. Do not prune a repository by hand while it may run.

## Alternatives considered

- **Giving the server the storage's keys**, or keys of its own: one server
  would hold every service's backups.
- **Sending the data through slipd**: slipd's server would carry every backup.
- **Running restic's rest-server**: one more service, which would need the keys.
- **One repository for all services**: more deduplication, but one password and
  one prune lock for everything.

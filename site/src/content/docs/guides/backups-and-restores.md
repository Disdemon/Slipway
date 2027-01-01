---
title: Backups and restores
description: Set where backups go, schedule database and volume backups, restore them, prove they restore, and recover Postgres to any minute.
sidebar: { order: 12 }
---

Backups go to an S3-compatible bucket (AWS S3, R2, B2, MinIO). You set the bucket once, then give each database or service a schedule.

## Set where backups go

```sh
echo $S3_SECRET | slip backups storage set --endpoint https://s3.us-east-1.amazonaws.com \
  --bucket my-backups --access-key AKIA...
slip backups storage            # show it
slip backups storage rm         # forget it; the backups stay in the bucket
```

The secret key is read from standard input. Other flags are `--region`, `--prefix` (a folder in the bucket) and `--path-style` (for MinIO and similar). Slipway writes and deletes a small test object when you save, so a mistake shows at once. In the Control Center this is the **Backup storage** card in Settings.

The same bucket also holds the [control-plane backup](/operations/control-plane-backup/). Volume backups are encrypted. Slipway does not encrypt database backups, or the archives an older agent makes: use the bucket's server-side encryption.

## Database backups

Set a schedule when you create the database, or later in the **Database** tab:

```sh
slip db create --project shop --backup daily --keep 7 db
slip backups --project shop db               # list the backups
slip backups now --project shop db           # back up now
slip backups restore --yes --project shop db 4
slip backups download --project shop db 4    # print a link, good for 15 minutes
```

- A backup of a PostgreSQL, MySQL or MariaDB server holds **every database** on it, not only the app's, and its line in the list names them. A restore brings all of them back, and makes those that are gone.
- A schedule is hourly, daily or weekly, and keeps the last 7 by default. Changing it does not deploy or restart anything.
- Retention only removes scheduled backups. Backups you make by hand stay.
- The server dumps the database inside its container and uploads it through a link slipd signs for that one file, so the bucket's keys stay with slipd.
- A restore replaces the databases' data with the backup. It loses what changed since. Databases made after the backup are left alone.
- A backup is made on the server's disk first, so it needs as much free disk as the compressed backup is large. For several PostgreSQL databases, add the size of the largest one's dump. It has six hours to finish.
- If the connection to the bucket drops, the upload is sent again a few times. A scheduled backup that still fails is made again half an hour later, up to three times, before it waits for its next turn.
- A backup over 1 GiB is uploaded in parts. If the connection drops, only the part it was sending is sent again. A server whose agent is older uploads in one go, which storage only takes up to 5 GiB: upgrade the server for larger ones.
- If the bucket's key is limited to certain actions, also allow `s3:AbortMultipartUpload` and `s3:ListBucketMultipartUploads`. Slipway uses them to clean up after an upload that was cut off.
- A failed backup sends the **backup_failed** alert. See [Logs, metrics and alerts](/guides/logs-metrics-alerts/).

Objects are named `<prefix><project>/<environment>/<service>/<time>-<n>.<ext>.gz`, so you can browse and restore them by hand.

**What is not in a database backup:** database users and their passwords. In PostgreSQL everything that is restored belongs to the database's own user. What other users may do comes back only while those users are there; if one is missing, the backup's line says so, and you give the rights again. A PostgreSQL database that lets nobody connect cannot be backed up, and the backup names it.

Backups made before a server was upgraded to this version hold only the app's database. They restore as before.

### Open one without Slipway

A PostgreSQL backup of one database is a `pg_dump` in its custom format. One of several is a tar archive with such a file for each database, although its name also ends in `.dump.gz`:

```sh
gunzip shop.dump.gz
tar -xf shop.dump                                # only if it holds several databases
pg_restore --no-owner -d app app.dump
```

Characters such as spaces in a database's name are written as in a web address, `%20`. A MySQL or MariaDB backup is plain SQL with all databases in it: `gunzip -c shop.sql.gz | mysql`.

## Volume backups

A service that has volumes has **More → Backups** on its page. Each service gets a [restic](https://restic.net) repository of its own in the same bucket. A backup sends only what changed since the last one, encrypted, and needs no copy on the server's disk. Owners, permissions, links and extended attributes are kept.

```sh
slip backups schedule --project shop --every daily --stop uploads   # --every off for only when asked
slip backups now --project shop uploads
slip backups restore --yes --project shop uploads 4
```

- `--every` is `hourly`, `daily`, `weekly` or `off`. `--keep N` sets how many to keep.
- Files are copied while the service runs. With `--stop`, a first pass copies them while it runs, then it stops for what changed since and starts again. Use it for files such as SQLite databases.
- A file that disappears while a running service is copied is noted on the backup. A file that cannot be read fails it.
- Once a week a backup also checks the repository. If the check fails, the backup is marked failed.
- A restore **backs up what is there first**. If that safety backup fails, the restore changes nothing. Then it stops the service, replaces the volumes' contents and starts it again. To undo a restore, restore the safety backup.
- If the server's agent restarts in the middle of a restore, the service stays stopped and the restore runs again. It does not start on files that are half there.
- A failed backup of volumes sends the **backup_failed** alert too.
- Safety backups are not counted in retention and are not removed by it.
- Download gives a `.tar.gz` with a folder per volume. The service's server makes it, so it must be connected.
- Deleting a service keeps its backups in the bucket.
- Backups made before an upgrade stay as they are, and a server whose agent is older keeps making whole archives, up to 5 GiB.
- A database's volumes are not copied this way: its backups are dumps.
- A copied environment or a preview does not get the schedule.

### Open them without Slipway

A repository is an ordinary restic repository. You need the bucket's keys and the repository's password. An admin finds both the address and the password under **More → Backups**, or:

```sh
slip backups repositories        # also lists those of deleted services
slip backups password svc_1a2b3c
```

Keep the password somewhere safe: if you lose Slipway's server and have no [control-plane backup](/operations/control-plane-backup/), nothing else opens these backups. Then, on any computer with restic:

```sh
export AWS_ACCESS_KEY_ID=... AWS_SECRET_ACCESS_KEY=... RESTIC_PASSWORD=...
restic -r s3:https://s3.us-east-1.amazonaws.com/my-backups/restic/svc_1a2b3c-9f8e7d6c snapshots
restic -r s3:https://s3.us-east-1.amazonaws.com/my-backups/restic/svc_1a2b3c-9f8e7d6c restore latest --target ./restored
```

Slipway's backup number is each snapshot's tag, such as `slipway-4`. Only read from the repository: Slipway removes its locks and clears it out itself.

## Restore drills

Every database's newest backup is restored and checked each day.

- The backup is restored into a throwaway container on the database's own server, with no network.
- The drill checks that the copy has the same number of tables and about as many rows, in all its databases together.
- You can add your own query that must return true or a number above 0.
- A failed drill turns the badge red and sends **Restore drill failed**. The **Database** tab shows when a restore was last verified.

```sh
slip drills --project shop db                                   # the drills, and when a restore was last verified
slip drills now --project shop db                               # restore the newest backup now
slip drills schedule --project shop --check "SELECT count(*) FROM orders" db
slip drills schedule --project shop --every weekly --at 04:30 db   # times are UTC
```

`--every` is `daily`, `weekly` or `off`. Drills work for every database engine, not for volume backups.

## Point-in-time recovery

PostgreSQL databases can also be restored to any minute of the last 7 days by default.

- Slipway ships the write-ahead log to your bucket about every minute, and takes a base backup each night.
- Turning it on restarts the database.
- If a piece of the log never reached the bucket, the **Database** tab and `slip pitr` say which times you cannot restore to. Slipway then makes a new base backup at once, and every time after it can be restored to again.
- A restore goes into a new database beside the old one, never over it.
- `slip pitr switch` then points the services at the new database and redeploys them. The old database stays until you remove it.

```sh
slip pitr --project shop db                            # how far back you can restore
slip pitr on --project shop --keep 14 db               # --keep DAYS, default 7
slip pitr restore --project shop --to 2026-12-13T09:41:00Z --as db-before db
slip pitr switch --yes --project shop db-before
slip pitr off --project shop db                        # what was shipped expires
```

`--to` is an RFC 3339 time. Without it, the restore uses the newest. A restore that would replay more than 4,000 log segments is refused: pick a time nearer a base backup.

## Learn more

- [ADR-012: Databases and backups](/adr/0012-databases/)
- [ADR-037: Volume backups](/adr/0037-volume-backups/)
- [ADR-090: Volume backups with restic](/adr/0090-restic-volume-backups/)
- [ADR-042: Restore drills and point-in-time recovery](/adr/0042-restore-drills-and-pitr/)
- [ADR-127: Backups of every database on a server](/adr/0127-backups-of-every-database/)
- [ADR-030: Control-plane backup](/adr/0030-control-plane-backup/)

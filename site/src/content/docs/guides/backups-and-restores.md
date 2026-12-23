---
title: Backups and restores
description: Set where backups go, schedule database and volume backups, restore them, prove they restore, and recover Postgres to any minute.
sidebar: { order: 11 }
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

The same bucket also holds the [control-plane backup](/operations/control-plane-backup/). Slipway does not encrypt database or volume backups: use the bucket's server-side encryption.

## Database backups

Set a schedule when you create the database, or later in the **Database** tab:

```sh
slip db create --project shop --backup daily --keep 7 db
slip backups --project shop db               # list the backups
slip backups now --project shop db           # back up now
slip backups restore --yes --project shop db 4
slip backups download --project shop db 4    # print a link, good for 15 minutes
```

- A schedule is hourly, daily or weekly, and keeps the last 7 by default.
- Retention only removes scheduled backups. Backups you make by hand stay.
- The server dumps the database inside its container and uploads it through a link slipd signs for that one file, so the bucket's keys stay with slipd.
- A restore replaces the database's data with the backup. It loses what changed since.
- A backup is limited to 5 GiB and needs that much free disk on the server while it runs.
- A failed backup sends the **backup_failed** alert. See [Logs, metrics and alerts](/guides/logs-metrics-alerts/).

Objects are named `<prefix><project>/<environment>/<service>/<time>-<n>.<ext>.gz`, so you can browse and restore them by hand.

## Volume backups

A service that has volumes has **More → Backups** on its page. All its volumes go into one `.tar.gz` in the same bucket, with a folder per volume and owners and permissions kept.

```sh
slip backups schedule --project shop --every daily --stop uploads   # --every off for only when asked
slip backups now --project shop uploads
slip backups restore --yes --project shop uploads 4
```

- `--every` is `hourly`, `daily`, `weekly` or `off`. `--keep N` sets how many to keep.
- Files are copied while the service runs. With `--stop`, the service stops for the copy and starts again once the archive is made. Use it for files such as SQLite databases.
- A restore **backs up what is there first**. If that safety backup fails, the restore changes nothing. Then it stops the service, replaces the volumes' contents and starts it again. To undo a restore, restore the safety backup.
- Safety backups are not counted in retention and are not removed by it.
- A database's volumes are not copied this way: its backups are dumps.
- A copied environment or a preview does not get the schedule.

## Restore drills

Every database's newest backup is restored and checked each day.

- The backup is restored into a throwaway container on the database's own server, with no network.
- The drill checks that the copy has the same number of tables and about as many rows.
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
- [ADR-042: Restore drills and point-in-time recovery](/adr/0042-restore-drills-and-pitr/)
- [ADR-030: Control-plane backup](/adr/0030-control-plane-backup/)

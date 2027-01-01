---
title: Control-plane backup
description: Back up slipd's database, master key and cluster certificate authority every night, and rebuild the control plane on a new server.
sidebar: { order: 2 }
---

If the server that runs slipd is lost, the control plane can come back from a backup. Turn it on in Settings → Backups → Backup of Slipway itself. It uses the same S3-compatible bucket as your database backups, so set that first. See [Backups and restores](/guides/backups-and-restores/).

## What a backup holds

One file, encrypted, with:

- a dump of slipd's database (without the week of metrics, which return as servers report);
- the master key file;
- the cluster's certificate authority and state-signing key;
- the folders that `slip up` uploaded.

It is encrypted to a **recovery key** that only you keep. slipd can make backups but cannot read them, so the bucket holds only ciphertext.

When you turn backups on, the dashboard shows the recovery key once. It starts with `SWRK1-`. Save it somewhere safe, and confirm that you did. **If you lose the recovery key, the backups cannot be read.**

## When backups run

- Every night at 03:00 server time, and an hour after a failure.
- On demand, from Settings.
- Before every self-upgrade.

Backups go under `slipway-control-plane/` beneath your bucket's prefix. After each upload, Slipway keeps the newest backup of each of the last 7 days and of each of the last 4 weeks, and deletes the rest of its own files there. Each backup and each failure is in the audit log. A backup that failed, or none for 48 hours, sends the **control_plane_backup** alert.

## Restore on a new server

On a fresh server, run the installer with `--restore`:

```sh
curl -fsSL https://github.com/Disdemon/Slipway/releases/latest/download/install.sh | sudo sh -s -- --domain slip.example.com --restore
```

Use the old `--domain` to keep the dashboard's address.

1. The installer installs as usual, then runs `slipd restore` before slipd first starts.
2. It asks for the backup storage and the recovery key. It can also read them from `SLIPD_RESTORE_*` and `SLIPD_RECOVERY_KEY`.
3. It restores the newest backup into the new, empty database. Use `slipd restore --backup NAME` or `--file PATH` for another. It puts the master key, the CA and the signing key in place.
4. slipd starts and migrates the database forward. This server's agent joins as a new server.

Restore refuses if slipd is running, if its database is not empty, or if the backup is from a newer slipd.

Afterwards:

- The other servers keep their identities, because their certificates chain to the restored CA. Servers that reach slipd by a DNS name reconnect once the name points at the new server. For the others, run `slip-agent repoint --server HOST:7443` on the server.
- Remove the old server with `slip nodes remove` so its apps move. If databases or files were only on it, this names them first: add `--delete-data` to go on without them, then restore each from its own backup.
- Changes after the last backup are lost, up to a day's, unless you pressed Back up now. Apps on the servers keep running.
- Images built on the lost server are not in the backup. Services whose image was there are built again.

The installer prints what is left to do, with the commands.

## The master key

Every secret slipd stores (service secrets, git tokens, API keys, the SMTP password, TOTP secrets) is encrypted in the database. The key that unlocks them is the master key, a file at `/etc/slipway/master.key` (mode 0600).

- **Back that file up with your database backups.** Without it, the secrets cannot be read. The control-plane backup includes it, which is safe because the backup is encrypted to the recovery key.
- If the database has secrets and the file is missing or holds another key, slipd refuses to start and names the key it needs.
- Anyone with root on the control plane's server can still read the secrets.

To replace the key, stop slipd and run:

```sh
slipd keys rotate
```

It re-wraps the data keys under a new master key. The secrets themselves are not rewritten. Database backups made before a rotation need the old key.

## Learn more

- [ADR-030: Control-plane backup](/adr/0030-control-plane-backup/)
- [ADR-027: Secrets at rest](/adr/0027-secrets-at-rest/)
- [Security](/operations/security/)

# ADR-030: Control-plane backup

**Status:** Accepted

## Context

Databases that apps use are backed up to S3 (ADR-012), but slipd's own
state was not. That state is the projects, services, settings and secrets in
its Postgres, the master key that seals those secrets (ADR-027), the cluster
CA every server's certificate chains to, and the key that signs each
server's desired state. If the control plane's server was lost, so was the
cluster: the other servers kept running their apps, but nothing could manage
them again.

## Decision

**What a backup holds.** One file, a tar inside an encryption layer:
a manifest, a `pg_dump --format=custom` of slipd's database (without the
week of metrics, which come back as servers report), the master key file,
and from the data directory `ca.crt`, `ca.key`, `state-signing.key` and the
`sources/` that `slip up` uploaded. pg_dump runs in the `postgres:17` image,
as the upgrade's dump does (ADR-029).

**A recovery key, not the master key.** The bundle is encrypted to a
recovery key: an X25519 key pair whose public half slipd keeps in the
database and whose private half is shown once, when backups are turned on,
as `SWRK1-` and 14 groups of four characters (the last few a check against
typing mistakes). slipd can make backups but cannot read them. The bucket
holds only ciphertext, so the master key may travel inside it. Rotating the
master key does not touch old backups; making a new recovery key does not
either (old backups still need the old key, until they are pruned).

The file is a header (magic, the key's id, a one-off X25519 public key),
then chunks of up to 64 KiB, each sealed with AES-256-GCM under a key
derived with HKDF-SHA256 from the X25519 secret. A chunk's nonce counts the
chunks and marks the last one, so chunks cannot be reordered, dropped or cut
off unnoticed (the STREAM construction). Everything comes from Go's standard
library.

**Where and when.** To the backup storage already set for database
backups, under `slipway-control-plane/` beneath its prefix, named
`<UTC time>-<id>.swbk`. Every night at 03:00 server time, an hour after a
failure, on demand from Settings, and before every self-upgrade (with
`slipd upgrade --skip-backup` to go without). After each upload slipd keeps
the newest backup of each of the last 7 days and of each of the last 4
weeks, and deletes the rest of its own files in that folder. Each backup,
and each failure, is in the audit log.

**Restore.** `install.sh --restore` installs as usual, then, before slipd
first starts, runs `slipd restore`: it asks for the storage and the recovery
key (or reads `SLIPD_RESTORE_*` and `SLIPD_RECOVERY_KEY`), restores the
newest backup (or `--backup NAME`, or `--file PATH`) into the new, empty
database, and puts the master key, the CA and the signing key in place.
It refuses if slipd runs or its database is not empty, and if the backup is
from a newer slipd. slipd then migrates the database forward as on any
start, and this server's agent joins as a new server.

Every server's desired-state generation moves ahead by a million on
restore. A server refuses a generation older than the one it has (so an old
signed state cannot be replayed), and it may have taken changes after the
backup was made.

The other servers keep their identities: their certificates chain to the
restored CA. Those that reach slipd by a DNS name reconnect once the name
points at the new server; for the others `slip-agent repoint --server
HOST:7443` changes the address they use. The restore prints what is left
to do, with the commands: remove the old server (`slip nodes remove`) so
its apps move, and repoint the servers.

## Consequences

- Losing the control plane's server is no longer the end of the cluster,
  as long as the recovery key was saved.
- Losing the recovery key means the backups made for it cannot be read. The
  dashboard says so when it shows the key, and asks the user to confirm it
  is saved.
- Changes after the last backup are lost on restore: up to a day's, unless
  someone presses Back up now. Apps the servers run are not lost; they
  follow the restored control plane's view.
- Builds' images live in each builder's registry (ADR-017), not in the
  backup: a service whose image was on the lost server is built again.

## Alternatives considered

- **Back up the master key apart, by hand.** Simpler, but people forget,
  and a rotated key makes older backups unreadable.
- **Encrypt with a passphrase.** A key derived from a passphrase is only as
  strong as the passphrase, and slipd would need it every night.
- **age or another library.** The format here is small and uses only the
  standard library; a dependency would not shorten it much.
- **Continuous archiving (WAL) of slipd's database.** Point-in-time
  recovery for the control plane is more than it needs: its database is
  small and changes slowly. Backlog item 26 covers it for app databases.

# ADR-027: Secrets at rest

**Status:** Accepted

## Context

slipd keeps every credential it is given in Postgres: services' secrets and
the variables resolved from them, git tokens and webhook secrets, the GitHub
App's private key, the S3 secret key for backups, the AI provider's API key,
the SMTP password, alert webhook URLs and signing secrets, and users' TOTP
secrets. Until now they were plain text, so anyone with a copy of the
database, such as a dump or a stolen backup volume, had them all. Coolify
and Dokploy both encrypt such values with a key outside the database.

## Decision

**A master key in a file on the server.** It is 32 random bytes in
`/etc/slipway/master.key` (mode 0600; `--master-key-file`, env
`SLIPD_MASTER_KEY_FILE`, default `master.key` in the data directory). slipd
makes it on first start, when the database has no sealed secrets, and warns
to back it up. If the database has sealed secrets and the file is missing or
holds another key, slipd refuses to start and says which key it needs (by a
short ID derived from the key) rather than make a new one. A key manager
(Vault, a cloud KMS) can come later as another way to unwrap the data keys.

**Envelope encryption, with a data key per project and one for settings.**
Each data key is 32 random bytes, stored in `data_keys` wrapped (AES-256-GCM)
by the master key, with the scope (`settings`, `project:<id>`) as associated
data so a wrapped key cannot be moved to another scope. A project's key is
made with the project and deleted with it. Cluster-wide secrets (GitHub App,
backup storage, AI, SMTP, alert channels, TOTP) use the settings key.

**Every secret column is sealed with AES-256-GCM.** A sealed value is text:
`sw1.` and the base64url of a random nonce and the ciphertext. The
associated data is the column it belongs to (`services.secrets`,
`smtp_settings.password`…), so a value copied into another column does not
open. JSON columns hold the sealed value as a JSON string. Hashes
(passwords, tokens, recovery codes) stay hashes; values the API shows
(an S3 access key, a node's WireGuard public key) are not sealed.

**Existing installs are sealed on upgrade.** Values without the `sw1.`
prefix still read as plain text. At start-up, slipd makes the missing data
keys and seals every plain value in one transaction, and logs how many.

**`slipd keys rotate` replaces the master key.** It makes a new key, writes
it next to the old as `master.key.new`, re-wraps every data key in one
transaction, then renames the new file over the old. If it stops in between,
the next start keeps whichever file the data keys match. The secrets
themselves are not rewritten. slipd holds a Postgres advisory lock while it
runs, and `rotate` refuses while another process holds it, because a running
slipd wraps new projects' keys with the master key it started with.

## Consequences

- The master key must be backed up with the database: a database backup
  without its key is unreadable. The installer prints this, and the key file
  stays out of database dumps.
- Anyone with root on the control plane's server can still read the secrets;
  this protects copies of the database, not the running server.
- SQL can no longer read or edit secret values; tests and tools go through
  the store.
- Database backups made before a rotation need the old key.
- A second slipd on the same database will not start.

## Alternatives considered

- **Key in an environment variable.** Easy to leak into process listings,
  logs and support bundles, and systemd units would carry it.
- **A key derived from the owner's password.** slipd could not deploy or
  send alerts after a restart until someone signed in.
- **Postgres `pgcrypto`.** The key would go to the database with every
  query, and into its logs.
- **One data key for everything.** Simpler, but per-project keys let a
  project's secrets go with its key when it is deleted, and leave room for
  per-project key management later.

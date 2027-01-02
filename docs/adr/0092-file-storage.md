# ADR-092: File storage that connects like a database

- **Status:** Accepted
- **Date:** 2026-12-24

## Context

An app that lets people upload files needs somewhere to keep them. A volume
ties the app to one server and one copy. Most frameworks can use S3-compatible
storage instead, and ADR-088 decided to offer an existing server for that, the
way databases are offered.

## Decision

**File storage is an engine beside the databases**, `garage`, with everything a
database has that makes sense: a volume, generated keys, variables others refer
to, backups, copies, moves, limits, `dokforge.toml`. It is
[Garage](https://garagehq.deuxfleurs.fr/) 2.6.0 (AGPL-3.0), run as its own
container, unchanged.

**One server, one copy.** Garage's `--single-node --default-bucket` sets it up on
its first start and makes the bucket and key named in its variables. Its index is
SQLite with syncing on, because its default, LMDB, can break in a power cut and
is meant for clusters that have other copies. The config file is one of ADR-056's:
a variable without secrets, mounted at `/etc/garage.toml`.

**An app connects with five variables**: `AWS_ENDPOINT_URL_S3`,
`AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY`, `AWS_REGION` and `S3_BUCKET`. The
first four are the names Amazon's own libraries read, so most code needs no
settings. The dashboard sets all five in one click. For a repository whose
example file asks for S3 settings, the first look (ADR-089) offers it too, but
only if the app lets one say where its storage is.

**The bucket in the host name.** Amazon's libraries ask for
`<bucket>.<host>/<file>` unless told otherwise. So the container also has the
name `<bucket>.<service>.<project>.internal` on its network, for the bucket it
was made with. On other servers, the agent's DNS (ADR-016) answers any one name
below a file storage's. Elsewhere, and for more buckets on the same server,
libraries need path-style addresses.

**It can have domains**, unlike a database, because browsers open links to files.
Its port is filled in. It gets no public TCP port, data tab, console or restore
drills. It has no shell: its image holds only the program. A path of another
service's domain cannot lead to it, as signed links are for a host and a path.

**Its backups are volume backups** (ADR-090), on the schedule a database has.
They always stop it for the second pass, so that the index and the files belong
together.

## Consequences

- Uploads work on a server of your own, without an account elsewhere.
- The files are on one disk. Backups are the second copy.
- It has no versioning, bucket policies or ACLs, which Garage lacks. Signed
  links, CORS rules, expiry and multipart uploads work.
- Changing only the secret key keeps it from starting. Changing both keys makes
  a new pair, and the old one keeps working until it is deleted.
- Within one major version it can be updated in place. Another is refused.

## Alternatives considered

- **RustFS, SeaweedFS, Ceph.** Ceph is for clusters. The other two would do.
  Garage was chosen because one small program with one config file sets itself up
  for one server.
- **A template.** There is one for RustFS, and it stays. A template does not
  connect to apps, or know that its volume needs a stop to be backed up.
- **More than one copy, across servers.** Garage can do it. It needs three
  servers to be worth it, and belongs with standby databases, later.
- **Files on a volume shared by servers.** That needs a network file system,
  which fails in ways apps do not expect.

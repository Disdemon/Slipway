# ADR-114: Large backups go to the bucket in parts

**Status:** Accepted

## Context

A database's dump and the nightly base backup of point-in-time recovery were uploaded with
one PUT ([ADR-012](0012-databases.md), [ADR-042](0042-restore-drills-and-pitr.md)). Storage
takes 5 GiB in one PUT, and Cloudflare's R2 a little less, so a database whose compressed
dump is larger could not be backed up at all. The upload failed only at its end, after the
whole dump was made. A connection that dropped just before the end also cost all of it.

S3's answer is a multipart upload: the object goes up in up to ten thousand parts, each of
which can be sent again on its own, and one request then makes the object of them.

## Decision

**The agent says how large the upload is, and slipd decides.** `GetBackupURL` has the size.
Above 1 GiB slipd starts a multipart upload and answers with a presigned URL for each part,
one to complete the upload and one to abort it. The bucket's keys stay with slipd, as before.
Up to 1 GiB nothing changes.

**Parts are 64 MiB, all the same size,** as R2 asks for. A backup of more than a thousand of
them has larger parts instead, so that the URLs fit in one answer. The largest backup there
can be is then about 5 TiB, which is also the largest object.

**The URLs last six hours,** as long as a backup may take, not one hour as for one PUT: the
last part starts late.

**The agent sends a part again** up to three times, after 2 seconds, 15 seconds and a minute,
when the connection dropped or the storage was too busy. An answer that will not change, such
as a refused signature, fails the backup at once. Storage can answer 200 to the last request
and then report an error in the body, so the agent reads it.

**Parts that were never put together are removed.** Nobody sees them in the bucket, and they
are paid for. The agent aborts an upload that fails or is stopped. Before slipd starts one, it
aborts what is left in that service's folder: earlier tries of the same backup, and anything
older than a backup may take. It touches no other folder. MinIO only lists an object's uploads
under its full name, and removes old ones itself after a day.

## Consequences

- A backup is limited by the server's free disk, not by 5 GiB. The dump is still made on disk
  before it is uploaded.
- An older agent sends no size and gets one URL, so its limit stays until it is upgraded. An
  older slipd ignores the size.
- Storage that knows no multipart uploads still gets backups that fit in one PUT.
- Keys that may only do some things need `s3:AbortMultipartUpload` and
  `s3:ListBucketMultipartUploads` for the cleaning up. Without them backups still work.
- The finished backup is one object, as before, so downloads and restores did not change.
- The control plane's own backup still goes up with one PUT.

## Alternatives considered

- **Streaming the dump straight into parts,** which would need no disk. A dump that fails
  halfway would have to be told from a finished one, base backups are read twice, and the
  size, which decides how large parts are, is not known. It can come later.
- **An rclone or restic container on the node.** Restic already does volumes
  ([ADR-090](0090-restic-volume-backups.md)). A dump is one file that people download and
  restore by hand, and should stay one object.
- **A call for each part's URL.** Fewer URLs at a time, but slipd would have to answer all
  through a long upload; as it is, one can go on while slipd restarts.

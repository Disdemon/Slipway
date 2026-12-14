# ADR-055: Signed releases

**Status:** Accepted

## Context

A release was trusted on its `SHA256SUMS`, downloaded from the same place as
the files (ADR-029). That catches a broken download, not a replaced one:
whoever can change a release's files can change its checksums. slipd runs as
root and installs what it downloads, and so does `install.sh`.

## Decision

**Keyless signing.** The release workflow signs every release file with
cosign, using the workflow's GitHub OIDC identity: Sigstore issues a
certificate that lasts minutes, and the signature goes into its public
transparency log. There is no key to store, leak or rotate. Each file `F` is
published with `F.sigstore.json`, a Sigstore bundle. The probe image is signed
by digest.

**SBOMs.** syft writes an SPDX SBOM for each binary, and one for the
dashboard's lock file, since slipd embeds it. They are listed in `SHA256SUMS`
and signed like any other file. Each platform of the probe image has its SBOM
attached as a signed attestation.

**What is accepted.** A signature of `SHA256SUMS` whose certificate was issued
by `https://token.actions.githubusercontent.com` to exactly

    https://github.com/Disdemon/Slipway/.github/workflows/release.yml@refs/tags/<version>

where `<version>` is the release being installed. Naming the version, not just
`v*`, keeps an older signed release from being served as a newer one. The
files are then checked against `SHA256SUMS`. There is no way to turn the check
off for a download. `release.yml` has no `workflow_call` trigger, so no other
repository's run can carry its identity.

**In slipd**, with [sigstore-go](https://github.com/sigstore/sigstore-go), so
nothing else has to be installed. It takes Sigstore's trusted root by TUF,
from the root compiled into it, and keeps it in its data directory. It checks
before it writes a release into that directory, and before it runs anything
from a folder. It asks for a certificate transparency proof, a transparency
log entry and a timestamp.

**Agents** check nothing new. They take their binary from slipd over their
mutually authenticated connection (ADR-029), and slipd checked it. A slipd
that lies about a binary could make an agent run anything anyway: it already
says which containers run there. So slip-agent and slip do not carry
sigstore-go.

**In install.sh**, with cosign: the script downloads one release of it, checks
it against a SHA-256 written into the script, uses it once and removes it.

**Folders.** `slipd upgrade --binaries DIR` and `install.sh --binaries DIR`
check a folder's signature when it has one. Without one they refuse, unless
`--unsigned` says these are binaries you built.

**No going back unasked.** An older release is signed just as well as a newer
one, so both the dashboard and `slipd upgrade` refuse a version below the
running one. `slipd upgrade --allow-downgrade` overrides it, for someone with
root on the server.

**Agents after an install.** slipd hands agents the binaries of its own
release. `install.sh` leaves both, with `SHA256SUMS` and its signature, in
slipd's release folder once it has verified them, so the first server does not
depend on GitHub and Sigstore being reachable.

**Who may tag.** The identity proves the release workflow ran on a `v*` tag,
so releases rely on a GitHub tag ruleset that limits who can create one. The
ruleset is a repository setting, not something the code can enforce.

**Checked before publishing.** The workflow builds in a job that can neither
sign nor publish, signs in a job that runs only cosign, then verifies the
result both ways, with slipd's own code and with `install.sh`'s cosign
command. Only then is the image pushed and the release published. Run by hand
on a branch, the workflow does all of it but publish, to rehearse. Its actions
are pinned to commits.

## Consequences

- The installer downloads cosign, a large binary, and both it and self-upgrade
  need to reach Sigstore as well as GitHub. An air-gapped server installs from
  a folder, unchecked, after checking it elsewhere.
- The installer's cosign is pinned by hand, in `install.sh` and the workflow.
- The signature proves which workflow run made a file, not that the code at
  that tag was reviewed. Without the tag ruleset, anyone with write access
  can make a signed release.
- `install.sh` itself is still piped from `main` over HTTPS. The signed copy
  in each release can be checked and run instead.
- Renaming the repository changes the identity: an installed slipd would
  refuse releases signed under the new name. A rename needs a release that
  accepts both first.
- slipd is about 5 MB larger.

## Alternatives considered

- **A signing key.** Simple to check with anything, but someone has to hold
  it, and losing or leaking it means shipping a new one to every install.
- **GitHub's artifact attestations.** Also Sigstore underneath, but verifying
  means GitHub's API or CLI. A bundle beside each file works from any mirror.
- **Checking in install.sh with the downloaded slipd.** The file being checked
  would be checking itself.
- **Checking in install.sh with openssl.** A signature check alone, without
  the certificate chain, identity and log, proves nothing about who signed,
  and doing all of that in shell is not something to write twice.
- **Signing only `SHA256SUMS`.** Enough for Slipway's own checks, but someone
  who fetches one file would need two steps to check it.

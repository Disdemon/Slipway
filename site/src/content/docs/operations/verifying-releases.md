---
title: Verifying releases
description: How Slipway's releases are signed, what the installer and self-upgrade check, and how to check a download yourself.
sidebar: { order: 4 }
---

Every file of a Slipway release is signed by the repository's release workflow, running on the release's tag. There is no signing key: GitHub vouches for the workflow's identity, [Sigstore](https://www.sigstore.dev/) issues a certificate for it that lasts minutes, and each signature is recorded in Sigstore's public transparency log.

## What Slipway checks for you

| | What it checks, before installing |
|---|---|
| The installer | `SHA256SUMS` was signed by the release workflow for this very version, and each binary matches it. |
| Self-upgrade (`slipd`) | The same, for its own binary and the agents' binaries. |
| Agents | Each takes its binary from slipd, over their mutually authenticated connection, and checks its SHA-256. |

If a check fails, nothing is installed, and the message says why. The signature is bound to the tag, so an older release's files cannot be passed off as a newer one.

Both need to reach Sigstore's `tuf-repo-cdn.sigstore.dev` for the current trusted root, beside GitHub. The installer does not need cosign installed: it downloads a pinned release of it, checks its SHA-256, uses it once and removes it.

## Files in a release

- The binaries, `slipd-linux-amd64` and so on, and `install.sh`.
- `SHA256SUMS`, which lists every file.
- `<file>.spdx.json`: what is in each binary, as an [SPDX](https://spdx.dev/) SBOM. `slipway-dashboard.spdx.json` lists the dashboard's JavaScript, which is built into `slipd`.
- `<file>.sigstore.json`: the signature of each of those files, `SHA256SUMS` included. It holds the certificate, the signature and the log entry.

## Check a download with cosign

[Install cosign](https://docs.sigstore.dev/cosign/system_config/installation/) 3 or later, then, for the files you downloaded:

```sh
VERSION=v0.1.0
FILE=slipd-linux-amd64

cosign verify-blob --bundle "$FILE.sigstore.json" \
  --certificate-identity "https://github.com/Disdemon/Slipway/.github/workflows/release.yml@refs/tags/$VERSION" \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  "$FILE"
```

It prints `Verified OK`. Anything else means the file is not what that release published: do not run it.

Keep the identity as it is, version included. A check without it accepts a signature from anyone at all.

To check many files at once, verify `SHA256SUMS` this way, then:

```sh
sha256sum -c --ignore-missing SHA256SUMS
```

## Check a download with slipd

`slipd` can check a folder of release files without cosign:

```sh
slipd verify-release --version v0.1.0 ./downloads
```

It checks the signature of `SHA256SUMS`, then every listed file that is in the folder. Use a `slipd` you already trust, not the one you are checking.

## Check the installer before running it

The [install command](/start/install/) pipes `install.sh` from the repository's `main` branch into a shell, so it trusts GitHub and HTTPS for the script itself. To check the script first, take the one from the release:

```sh
VERSION=v0.1.0
base="https://github.com/Disdemon/Slipway/releases/download/$VERSION"
curl -fsSLO "$base/install.sh" -O "$base/install.sh.sigstore.json"

cosign verify-blob --bundle install.sh.sigstore.json \
  --certificate-identity "https://github.com/Disdemon/Slipway/.github/workflows/release.yml@refs/tags/$VERSION" \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  install.sh

sudo sh install.sh --version "$VERSION" --domain slip.example.com
```

## The probe image

`ghcr.io/disdemon/slip-probe` is signed the same way:

```sh
VERSION=v0.1.0
cosign verify "ghcr.io/disdemon/slip-probe:$VERSION" \
  --certificate-identity "https://github.com/Disdemon/Slipway/.github/workflows/release.yml@refs/tags/$VERSION" \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
```

Each platform's image carries its SBOM as a signed attestation. Find the platform's digest with `docker buildx imagetools inspect`, then:

```sh
cosign verify-attestation --type spdxjson "ghcr.io/disdemon/slip-probe@sha256:..." \
  --certificate-identity "https://github.com/Disdemon/Slipway/.github/workflows/release.yml@refs/tags/$VERSION" \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
```

## Your own builds

`slipd upgrade --binaries DIR` installs from a folder. A folder from a release has its signature, which is checked. A folder you built with `deploy/build-release.sh` has none, so it takes `--unsigned`:

```sh
sudo slipd upgrade --binaries dist --unsigned
```

`--unsigned` never applies to a download, and a folder whose signature is wrong is refused with or without it.

`install.sh --binaries DIR` follows the same rule. For a release's folder, say which release it is:

```sh
sudo sh install.sh --binaries ./downloads --version v0.1.0 --domain slip.example.com
sudo sh install.sh --binaries dist --unsigned --domain slip.example.com
```

## What a signature does not tell you

It says which workflow run made the files, not that the code is free of flaws. Someone who can create a `v*` tag in the repository can make a signed release, so releases rely on a GitHub tag ruleset that limits who can. To report a flaw, see the [security policy](https://github.com/Disdemon/Slipway/security/policy).

## Learn more

- [ADR-055: Signed releases](/adr/0055-signed-releases/)
- [ADR-029: Self-upgrade](/adr/0029-self-upgrade/)

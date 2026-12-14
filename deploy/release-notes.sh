#!/bin/sh
# Prints CHANGELOG.md's section for a release tag, and fails if it has none.
# A pre-release (v1.2.3-rc.1) without its own section uses its release's.
# Usage: deploy/release-notes.sh vX.Y.Z
set -eu
tag="${1:?usage: release-notes.sh vX.Y.Z}"
section() {
	awk -v want="## $1" '
		/^## / { found = ($0 == want || index($0, want " ") == 1); next }
		found' CHANGELOG.md
}
notes="$(section "$tag")"
[ -n "$notes" ] || notes="$(section "${tag%%-*}")"
if [ -z "$notes" ]; then
	echo "CHANGELOG.md has no section \"## $tag\"" >&2
	exit 1
fi
printf '%s\n' "$notes"

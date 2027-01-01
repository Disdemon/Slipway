#!/bin/sh
# Writes the index.json of the tested templates that is published now to FILE,
# exactly as it was signed. Without one it writes nothing. For CI.
# Usage: deploy/published-templates.sh FILE
set -eu
out="${1:?usage: published-templates.sh FILE}"
rm -f "$out"
# Not being able to ask is not the same as there being none.
[ -n "$(git ls-remote origin refs/heads/tested-templates)" ] || { echo "nothing is published yet" >&2; exit 0; }
git fetch -q origin tested-templates
git show FETCH_HEAD:tested.json | jq -j .index >"$out"

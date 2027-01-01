#!/bin/sh
# Puts one file on a branch that holds nothing else and has one commit, and
# prints that commit. For CI.
# Usage: deploy/push-file.sh BRANCH NAME FILE MESSAGE
set -eu
usage="usage: push-file.sh BRANCH NAME FILE MESSAGE"
branch="${1:?$usage}"
name="${2:?$usage}"
file="$(git hash-object -w --no-filters "${3:?$usage}")"
# A commit without a parent, made next to the checkout's own files.
tree="$(printf '100644 blob %s\t%s\n' "$file" "$name" | git mktree)"
commit="$(git -c user.name="github-actions[bot]" -c user.email="41898282+github-actions[bot]@users.noreply.github.com" \
	commit-tree -m "${4:?$usage}" "$tree")"
git push -qf origin "$commit:refs/heads/$branch"
echo "$commit"

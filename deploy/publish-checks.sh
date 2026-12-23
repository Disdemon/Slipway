#!/bin/sh
# Adds the results of check-community.sh to checks.json on the branch
# catalogue-checks, which holds nothing else and has one commit. Results of
# apps that were not tried stay, and those of apps that are gone go. For CI.
# With --dry-run it only says what it would write.
# Usage: deploy/publish-checks.sh DIR [--dry-run]
set -eu
dir="${1:?usage: publish-checks.sh DIR [--dry-run]}"
branch=catalogue-checks
new="$(mktemp)"
find "$dir" -name '*.jsonl' -exec cat {} + >"$new"
[ -s "$new" ] || { echo "no results"; exit 0; }
old='{"version":1,"apps":{}}'
if git fetch -q --depth 1 origin "$branch" 2>/dev/null; then
	old="$(git show FETCH_HEAD:checks.json)"
fi
have="$(mktemp)"
checks="$(mktemp)"
# shellcheck disable=SC2012 # names are letters, digits and dashes
ls catalogue/templates | jq -R . | jq -cs . >"$have"
printf '%s\n' "$old" | jq -S --slurpfile new "$new" --slurpfile have "$have" '
	.apps += ([$new[] | {key: .name, value: del(.name)}] | from_entries)
	| .apps |= with_entries(select(.key as $k | $have[0] | index($k)))' >"$checks"
jq -r '"\([.apps[] | select(.ok)] | length) of \(.apps | length) apps start"' "$checks"
[ "${2:-}" != --dry-run ] || { cat "$checks"; exit 0; }
# A commit without a parent, made next to the checkout's own files.
file="$(git hash-object -w "$checks")"
tree="$(printf '100644 blob %s\tchecks.json\n' "$file" | git mktree)"
commit="$(git -c user.name="github-actions[bot]" -c user.email="41898282+github-actions[bot]@users.noreply.github.com" \
	commit-tree -m "Which community apps start" "$tree")"
git push -qf origin "$commit:refs/heads/$branch"

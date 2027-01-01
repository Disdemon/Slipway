#!/bin/sh
# Upgrades one published release to another as its users do, run by CI on a
# fresh Ubuntu runner: dokd downloads the release from GitHub, checks its
# signature and installs it. Needs root, Docker, jq, and free ports 80, 443
# and 7443.
# Usage: sudo deploy/test-signed-upgrade.sh FROM TO
set -eu
from="${1:?usage: test-signed-upgrade.sh FROM TO}"
to="${2:?usage: test-signed-upgrade.sh FROM TO}"
releases="https://github.com/${GITHUB_REPOSITORY:-Disdemon/DokForge}/releases"
domain="dokforge.localhost"
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
fail() {
	echo "FAIL: $*" >&2
	/usr/local/bin/dokd upgrade status >&2 || true
	journalctl -u dokd-upgrade -u dokd -u dok-agent --no-pager -n 100 >&2 || true
	exit 1
}
api() { # METHOD PATH [BODY]
	curl --fail-with-body -sS -k -m 30 --resolve "$domain:443:127.0.0.1" -b "$work/jar" -c "$work/jar" \
		-H "X-Dokforge-Request: 1" -H "Content-Type: application/json" \
		-X "$1" "https://$domain$2" ${3:+--data "$3"}
}
running_version() { curl -fsS -m 5 http://127.0.0.1:7070/api/v1/version | jq -r .version; }

[ "$from" != "$to" ] || fail "there is only one release, $from"
echo "--- install $from"
curl -fsSL -o "$work/install.sh" "$releases/download/$from/install.sh" || fail "download $from's installer"
# shellcheck disable=SC2046 # none, or two arguments
sh "$work/install.sh" --version "$from" --domain "$domain" $(sh deploy/test-address.sh) || fail "install $from"
[ "$(running_version)" = "$from" ] || fail "dokd runs $(running_version), not $from"
api POST /api/v1/auth/setup "{\"code\":\"$(cat /var/lib/dokd/setup-code)\",\"email\":\"ci@example.com\",\"password\":\"correct-horse-battery\"}" >/dev/null || fail "setup"

echo "--- upgrade to $to"
/usr/local/bin/dokd upgrade --version "$to" || fail "$from could not upgrade itself to $to"
[ "$(running_version)" = "$to" ] || fail "dokd runs $(running_version), not $to"
/usr/local/bin/dok-agent version | grep -qF "$to" || fail "this server's agent was not upgraded"
i=0
until api GET /api/v1/auth/session 2>/dev/null | grep -q ci@example.com; do
	i=$((i + 1))
	[ "$i" -lt 30 ] || fail "signed out by the upgrade, or the dashboard is not served"
	sleep 2
done
echo "PASS"

#!/bin/sh
# End-to-end test of deploy/install.sh, run by CI on a fresh Ubuntu runner:
# install from built binaries, make the owner account with the setup code,
# deploy a container at a domain and reach it through the edge proxy, then
# run the installer again as an upgrade. Needs root, Docker and free ports
# 80, 443 and 7443. Usage: sudo deploy/test-install.sh DIST
set -eu
dist="${1:?usage: test-install.sh DIST}"
domain="slipway.localhost"
jar="$(mktemp)"
trap 'rm -f "$jar"' EXIT

fail() {
	echo "FAIL: $*" >&2
	journalctl -u slipd -u slip-agent --no-pager -n 80 >&2 || true
	exit 1
}
# api METHOD PATH [BODY]: a request to the dashboard through the edge proxy.
api() {
	curl -fsS -k --resolve "$domain:443:127.0.0.1" -b "$jar" -c "$jar" \
		-H "X-Slipway-Request: 1" -H "Content-Type: application/json" \
		-X "$1" "https://$domain$2" ${3:+--data "$3"}
}
node_connected() { api GET /api/v1/nodes | grep -q '"connected":true'; }
web_serves() { curl -fsS -k --resolve web.localhost:443:127.0.0.1 https://web.localhost/ | grep -q nginx; }
retry() { # TRIES DESCRIPTION COMMAND...
	n="$1" what="$2"
	shift 2
	i=0
	until "$@" >/dev/null 2>&1; do
		i=$((i + 1))
		[ "$i" -lt "$n" ] || fail "$what"
		sleep 2
	done
}

echo "--- install"
sh deploy/install.sh --binaries "$dist" --domain "$domain"

echo "--- dashboard through the edge proxy"
api GET /healthz | grep -q ok || fail "no /healthz through Caddy"
code="$(cat /var/lib/slipd/setup-code)" || fail "no setup code file"
[ "$(stat -c %a /var/lib/slipd/setup-code)" = 600 ] || fail "setup code file is not 0600"
api POST /api/v1/auth/setup "{\"code\":\"$code\",\"email\":\"ci@example.com\",\"password\":\"correct-horse-battery\"}" >/dev/null ||
	fail "setup through the dashboard domain"
[ ! -e /var/lib/slipd/setup-code ] || fail "setup code file left after setup"

echo "--- this server joined"
retry 30 "the local node never connected" node_connected
api GET /api/v1/nodes

echo "--- a service at its own domain"
api PUT /api/v1/projects/default/services/web '{"image":"nginx:1.27-alpine","domains":[{"host":"web.localhost","port":80}]}' >/dev/null ||
	fail "deploy"
retry 90 "web.localhost never served nginx" web_serves
api PUT /api/v1/projects/default/services/taken '{"image":"nginx:1.27-alpine","domains":[{"host":"slipway.localhost","port":80}]}' >/dev/null 2>&1 &&
	fail "a service took the dashboard's domain"

echo "--- upgrade"
sh deploy/install.sh --binaries "$dist"
api GET /api/v1/auth/session | grep -q ci@example.com || fail "signed out by the upgrade"
retry 60 "web.localhost not served after the upgrade" web_serves

echo "PASS"

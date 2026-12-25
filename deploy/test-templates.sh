#!/bin/sh
# Deploys templates on a fresh server and checks each works, as CI does for
# the templates a pull request changes and for all of them every week:
# install Slipway from built binaries, deploy each template through the
# API with test inputs, wait for its services to run, then fetch its check
# at its domain through the edge proxy. Needs root, Docker, jq, and free
# ports 80, 443 and 7443. See docs/adr/0021-templates.md.
# Usage: sudo deploy/test-templates.sh DIST TEMPLATE...
set -eu
dist="$(realpath "${1:?usage: test-templates.sh DIST TEMPLATE...}")"
shift
[ "$#" -gt 0 ] || { echo "usage: test-templates.sh DIST TEMPLATE..." >&2; exit 2; }
domain="slipway.localhost"
project="t"
jar="$(mktemp)"
trap 'rm -f "$jar"' EXIT

# api METHOD PATH [BODY]: a request to the API through the edge proxy.
api() {
	if ! api_answer="$(curl --fail-with-body -sS -k --resolve "$domain:443:127.0.0.1" -b "$jar" -c "$jar" \
			-H "X-Slipway-Request: 1" -H "Content-Type: application/json" \
			-X "$1" "https://$domain$2" ${3:+--data "$3"})"; then
		printf '%s\n' "$api_answer" >&2 # why
		return 1
	fi
	printf '%s\n' "$api_answer"
}

# report shows what each service of a template is doing, and its logs.
report() {
	echo "--- services" >&2
	api GET "/api/v1/projects/$project/services" |
		jq -r '.services[] | "\(.name): \(.status.state // "-") deploy \(.deploy.number) \(.deploy.status) \(.deploy.message // "")"' >&2 || true
	for s in $(api GET "/api/v1/projects/$project/services" | jq -r '.services[].name' 2>/dev/null); do
		echo "--- logs of $s" >&2
		api GET "/api/v1/projects/$project/services/$s/logs?lines=80" | jq -r '.logs, (.failed_logs // empty)' >&2 || true
	done
	journalctl -u slipd -u slip-agent --no-pager -n 60 >&2 || true
}
fail() {
	echo "FAIL: $*" >&2
	report
	exit 1
}

echo "--- install"
edge="$(sh deploy/test-address.sh)"
# shellcheck disable=SC2086 # none, or two arguments
sh deploy/install.sh --binaries "$dist" --unsigned --domain "$domain" $edge
code="$(cat /var/lib/slipd/setup-code)" || fail "no setup code file"
api POST /api/v1/auth/setup "{\"code\":\"$code\",\"email\":\"ci@example.com\",\"password\":\"correct-horse-battery\"}" >/dev/null ||
	fail "set up the owner account"
api POST /api/v1/projects "{\"name\":\"$project\"}" >/dev/null || fail "create project $project"

for name in "$@"; do
	echo "--- $name"
	t="$(api GET "/api/v1/templates/$name")" || fail "no template $name"
	# Test inputs: the domain is NAME.localhost, another domain input
	# KEY.NAME.localhost (without _domain), an email ci@example.com.
	inputs="$(printf '%s\n' "$t" | jq -c --arg n "$name" '[.inputs[] |
		{key: .key, value: (if .kind == "domain" then (if .key == "domain" then $n + ".localhost"
			else (.key | sub("_domain$"; "") | gsub("_"; "-")) + "." + $n + ".localhost" end)
		elif .kind == "email" then "ci@example.com" else (.default // "ci") end)}] | from_entries')"
	host="$name.localhost"
	deployed="$(api POST "/api/v1/projects/$project/templates/$name" "{\"inputs\":$inputs}")" || fail "deploy $name"
	printf '%s\n' "$deployed" | jq -e '.stack.warnings == []' >/dev/null || fail "$name deployed with warnings: $deployed"
	services="$(printf '%s\n' "$deployed" | jq -r '.stack.services[]')"

	# Wait for every service to run its first deploy; a failed deploy ends
	# the wait at once.
	i=0
	while :; do
		waiting=""
		for s in $services; do
			st="$(api GET "/api/v1/projects/$project/services/$s")" || fail "read $s"
			if printf '%s\n' "$st" | jq -e '.deploy.status == "failed"' >/dev/null; then
				fail "$s did not deploy: $(printf '%s\n' "$st" | jq -r '.deploy.message')"
			fi
			printf '%s\n' "$st" | jq -e '.status.state == "running" and .status.current' >/dev/null || waiting="$waiting $s"
		done
		[ -z "$waiting" ] && break
		i=$((i + 1))
		[ "$i" -lt 450 ] || fail "still waiting for$waiting after 15 minutes"
		sleep 2
	done
	echo "$name: running"

	# Its check: an answer below 400, or the status it names, with the text
	# it names, through the edge proxy at its domain.
	path="$(printf '%s\n' "$t" | jq -r '.check.path')"
	want_status="$(printf '%s\n' "$t" | jq -r '.check.status // 0')"
	contains="$(printf '%s\n' "$t" | jq -r '.check.contains // ""')"
	body="$(mktemp)"
	i=0
	while :; do
		got="$(curl -sk -o "$body" -w '%{http_code}' --max-time 20 --resolve "$host:443:127.0.0.1" "https://$host$path" || echo 000)"
		ok=1
		if [ "$want_status" -gt 0 ]; then [ "$got" = "$want_status" ] || ok=0; else [ "$got" -ge 200 ] && [ "$got" -lt 400 ] || ok=0; fi
		[ -z "$contains" ] || grep -qF -- "$contains" "$body" || ok=0
		[ "$ok" = 1 ] && break
		i=$((i + 1))
		[ "$i" -lt 60 ] || { head -c 2000 "$body" >&2; echo >&2; fail "https://$host$path answered $got, not what [check] wants"; }
		sleep 5
	done
	rm -f "$body"
	echo "$name: https://$host$path answered $got"
done
echo "PASS"

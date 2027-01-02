#!/bin/sh
# Deploys community apps one after another on a fresh server and writes down
# which start and answer: install DokForge from built binaries, add the
# catalogue, then for each app deploy it with test inputs, wait until every
# deploy has gone well, open its page through the edge proxy, and delete it.
# An app that fails is a result, not an error of this script, unless it asks
# for something only its user has, such as a key of another service. Needs root,
# Docker, jq, and free ports 80, 443 and 7443. For CI machines only: it
# deletes every unused image and volume. See docs/adr/0081-catalogue-checks.md.
# Usage: sudo deploy/check-community.sh DIST CATALOGUE_URL RESULTS APP...
set -eu
usage="usage: check-community.sh DIST CATALOGUE_URL RESULTS APP..."
dist="$(realpath "${1:?$usage}")"
catalogue="${2:?$usage}"
results="${3:?$usage}"
shift 3
[ "$#" -gt 0 ] || { echo "$usage" >&2; exit 2; }
domain="dokforge.localhost"
jar="$(mktemp)"
body="$(mktemp)"
trap 'rm -f "$jar" "$body"' EXIT
minutes="${CHECK_MINUTES:-8}" # one app may take to start, downloads included

# api METHOD PATH [BODY]: a request to the API through the edge proxy.
api() {
	curl -fsS -k --max-time 120 --resolve "$domain:443:127.0.0.1" -b "$jar" -c "$jar" \
		-H "X-Dokforge-Request: 1" -H "Content-Type: application/json" \
		-X "$1" "https://$domain$2" ${3:+--data "$3"}
}
die() {
	echo "FAIL: $*" >&2
	journalctl -u dokd -u dok-agent --no-pager -n 60 >&2 || true
	exit 1
}

echo "--- install"
edge="$(sh deploy/test-address.sh)"
# shellcheck disable=SC2086 # none, or two arguments
sh deploy/install.sh --binaries "$dist" --unsigned --domain "$domain" $edge
code="$(cat /var/lib/dokd/setup-code)" || die "no setup code file"
api POST /api/v1/auth/setup "{\"code\":\"$code\",\"email\":\"ci@example.com\",\"password\":\"correct-horse-battery\"}" >/dev/null ||
	die "set up the owner account"
api POST /api/v1/template-catalogues "{\"id\":\"ci\",\"title\":\"CI\",\"url\":\"$catalogue\"}" |
	jq -e '.templates > 0' >/dev/null || die "the catalogue $catalogue did not load"

# check APP PROJECT: deploys an app and opens its page. It sets why to what
# went wrong, or to nothing.
check() {
	t="$(api GET "/api/v1/templates/$1?catalogue=ci")" || { why="not in the catalogue"; return 0; }
	# Test inputs: the domain is APP.localhost, another domain input
	# KEY.APP.localhost (without _domain), an email ci@example.com.
	inputs="$(printf '%s\n' "$t" | jq -c --arg n "$1" '[.inputs[] |
		{key: .key, value: (if .kind == "domain" then (if .key == "domain" then $n + ".localhost"
			else (.key | sub("_domain$"; "") | gsub("_"; "-")) + "." + $n + ".localhost" end)
		elif .kind == "email" then "ci@example.com" else (.default // "ci") end)}] | from_entries')"
	# Without -f, to have what DokForge says when it refuses.
	got="$(curl -sS -k --max-time 120 --resolve "$domain:443:127.0.0.1" -b "$jar" -H "X-Dokforge-Request: 1" \
		-H "Content-Type: application/json" -d "{\"inputs\":$inputs}" \
		"https://$domain/api/v1/projects/$2/templates/$1?catalogue=ci")" || got='{"error":"no answer"}'
	why="$(printf '%s\n' "$got" | jq -r 'if .stack then "" else "DokForge did not deploy it: \(.error)" end')"
	[ -z "$why" ] || return 0
	until="$(($(date +%s) + minutes * 60))"
	while :; do
		all="$(api GET "/api/v1/projects/$2/services")" || die "DokForge stopped answering"
		why="$(printf '%s\n' "$all" | jq -r '[.services[] | select(.deploy.status == "failed") | "\(.name): \(.deploy.message)"][0] // ""')"
		[ -z "$why" ] || return 0
		waiting="$(printf '%s\n' "$all" | jq -r '[.services[] | select(.deploy.status != "succeeded") | .name] | join(", ")')"
		[ -n "$waiting" ] || break
		[ "$(date +%s)" -lt "$until" ] || { why="$waiting did not become ready in $minutes minutes$(printf '%s\n' "$all" | jq -r '[.services[] | select(.deploy.status != "succeeded") | .status.message // "" | select(. != "")][0] // "" | if . == "" then "" else ": " + . end')"; return 0; }
		sleep 3
	done
	# Any answer of the app itself will do: many have a sign-in page or only
	# an API. 5xx is the proxy without an app behind it, or a broken app.
	# Then it has to stay up for a while.
	path="$(printf '%s\n' "$t" | jq -r '.check.path')"
	want="$(printf '%s\n' "$t" | jq -r '.check.status // 0')"
	# The app may answer at a part of its domain only, as dashboard.APP.localhost.
	host="$(printf '%s\n' "$all" | jq -r --arg n "$1" '([.services[].domains[]?] | map(.host)) as $all |
		([.services[] | select(.name == $n) | .domains[]?] | map(.host)) as $own |
		if ($all | index($n + ".localhost")) or ($own | length) == 0 then $n + ".localhost" else $own[0] end')"
	i=0
	while :; do
		got="$(curl -sk -o "$body" -w '%{http_code}' --max-time 20 --resolve "$host:443:127.0.0.1" "https://$host$path" || true)"
		[ "$got" != "$want" ] || break
		case "$got" in [1234]??) grep -q "^No DokForge service has this domain" "$body" || break ;; esac
		i=$((i + 1))
		[ "$i" -lt 20 ] || { why="its page answered $got"; return 0; }
		sleep 3
	done
	sleep 15
	why="$(api GET "/api/v1/projects/$2/services" | jq -r '[.services[] | select(.status.state == "failed" or .status.state == "starting") |
		"\(.name) did not stay up"][0] // ""')" || die "DokForge stopped answering"
}

# report shows what each service of a project was doing, and its logs.
report() {
	all="$(api GET "/api/v1/projects/$1/services")" || return 0
	printf '%s\n' "$all" | jq -r '.services[] | "\(.name): \(.status.state // "-"), deploy \(.deploy.status) \(.deploy.message // "") \(.status.message // "")"'
	for s in $(printf '%s\n' "$all" | jq -r '.services[].name'); do
		echo "--- logs of $s"
		api GET "/api/v1/projects/$1/services/$s/logs?lines=40" | jq -r '.logs, (.failed_logs // empty)' | tail -n 60 || true
	done
}

# clear deletes a project's services, and what they leave on the disk.
clear() {
	# Twice: one that others refer to may have to go after them.
	for _ in 1 2; do
		for s in $(api GET "/api/v1/projects/$1/services" | jq -r '.services[].name'); do
			api DELETE "/api/v1/projects/$1/services/$s" >/dev/null 2>&1 || true
		done
	done
	i=0
	while [ -n "$(docker ps -aq --filter "label=dokforge.workload" | head -n 1)" ] && [ "$i" -lt 30 ]; do
		i=$((i + 1))
		sleep 2
	done
	docker volume prune -af >/dev/null 2>&1 || true
	docker image prune -af >/dev/null 2>&1 || true
}

: >"$results"
n=0
for app in "$@"; do
	n=$((n + 1))
	echo "::group::$app ($n of $#)"
	start="$(date +%s)"
	why=""
	digest=""
	api POST /api/v1/projects "{\"name\":\"c$n\"}" >/dev/null || die "create project c$n"
	check "$app" "c$n"
	digest="$(printf '%s\n' "$t" | jq -r '.digest // ""')"
	needs="$(printf '%s\n' "$t" | jq -r '[.inputs[]? | select((.kind | IN("domain", "email") | not) and (.optional | not) and (.default // "") == "") | .label] | join(", ")')"
	[ -z "$why" ] || report "c$n" || true
	clear "c$n"
	echo "::endgroup::"
	# What the machine or a registry ran out of says nothing of the app.
	case "$why" in
	*"no space left"* | *toomanyrequests* | *"rate limit"* | *"i/o timeout"* | *"TLS handshake timeout"*)
		echo "SKIP $app: $why"
		continue ;;
	esac
	if [ -n "$why" ] && [ -n "$needs" ]; then
		echo "SKIP $app: it cannot be tried without your own $needs ($why)"
		continue
	fi
	if [ -z "$why" ]; then echo "OK   $app ($(($(date +%s) - start)) s)"; else echo "FAIL $app: $why"; fi
	jq -cn --arg name "$app" --arg digest "$digest" --arg at "$(date -u +%Y-%m-%d)" --arg why "$why" \
		'{name: $name, digest: $digest, at: $at, ok: ($why == ""), why: ($why | .[:200])}' >>"$results"
done
echo "$(jq -s 'map(select(.ok)) | length' "$results") of $(wc -l <"$results") started"

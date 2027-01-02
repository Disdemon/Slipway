#!/bin/sh
# Upgrades the newest published release to this code, as its users will, run
# by CI on a fresh Ubuntu runner: install the release from GitHub, signature
# and all, with an app, databases and a second server on it; upgrade while
# the app is probed ten times a second; then check that nothing was lost, that
# no app was restarted, that a server still on the old version goes on
# working, and that it can follow. At last this code upgrades itself, and is cut
# off as by a reboot. NEXT holds dokd and dok-agent of this code, with a
# version newer than any release, and SHA256SUMS; NEXT-later holds the same with
# a still newer version, and without it that last part is left out. Until there
# is a release of DokForge, NEXT-first stands in for it: this code, as the
# release it will be, so that nobody is left with one that cannot upgrade
# itself. Needs root, Docker, jq, WireGuard in the kernel, and free ports 80, 443
# and 7443.
# Usage: sudo deploy/test-upgrade.sh NEXT [vX.Y.Z]
set -eu
next="$(realpath "${1:?usage: test-upgrade.sh NEXT [vX.Y.Z]}")"
releases="https://github.com/${GITHUB_REPOSITORY:-Disdemon/DokForge}/releases"
from="${2:-}"
if [ -z "$from" ]; then
	from="$(curl -fsSL -o /dev/null -w '%{url_effective}' "$releases/latest")"
	from="${from##*/}"
fi
case "$from" in
# Called Slipway then. Nobody had it installed, so nothing upgrades from it.
v0.[0-5].*)
	first="$next-first"
	[ -d "$first" ] || { echo "there is no release of DokForge yet to upgrade, and no $first to stand in for it" >&2; exit 1; }
	from="$("$first/dokd-linux-amd64" -version | awk '{ print $2 }')"
	;;
*) first="" ;;
esac
# How long the app may be away, in milliseconds. A release with another
# version of Caddy replaces the edge proxy, which holds ports 80 and 443.
most_away=5000
domain="dokforge.localhost"
jar="$(mktemp)"
old="$(mktemp -d)"
shm="$(mktemp -d /dev/shm/upgrade.XXXXXX)"
cleanup() {
	touch "$shm/stop"
	docker rm -f node2 >/dev/null 2>&1 || true
	sleep 1
	rm -rf "$jar" "$old" "$shm"
}
trap cleanup EXIT

log() { printf '%s %s\n' "$(date +%T)" "$*"; }
fail() {
	echo "FAIL: $*" >&2
	report >&2 || true
	/usr/local/bin/dokd upgrade status >&2 || true
	journalctl -u dokd-upgrade -u dokd -u dok-agent --no-pager -n 160 >&2 || true
	docker ps -a >&2 || true
	docker exec node2 tail -n 60 /var/log/dok-agent.log >&2 || true
	exit 1
}
# api METHOD PATH [BODY]: a request to the dashboard through the edge proxy.
api() {
	if ! api_answer="$(curl --fail-with-body -sS -k -m 30 --resolve "$domain:443:127.0.0.1" -b "$jar" -c "$jar" \
			-H "X-Dokforge-Request: 1" -H "Content-Type: application/json" \
			-X "$1" "https://$domain$2" ${3:+--data "$3"})"; then
		printf '%s\n' "$api_answer" >&2 # why
		return 1
	fi
	printf '%s\n' "$api_answer"
}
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
page() { curl -fsS -k -m 2 --resolve web.localhost:443:127.0.0.1 https://web.localhost/; }
serves() { page | grep -q "$1"; }
running_version() { curl -fsS -m 5 http://127.0.0.1:7070/api/v1/version | jq -r .version; }
# deployed SERVICE: it runs in its newest version, and its deploy is over.
deployed() { api GET "/api/v1/projects/shop/services/$1" | jq -e '.status.state == "running" and .status.current and .deploy.status == "succeeded"'; }
# container WORKLOAD: its containers on this server; on_node2 COMMAND: there.
container() { docker ps -q --no-trunc --filter "label=dokforge.workload=$1"; }
on_node2() { docker exec node2 "$@"; }
far_container() { on_node2 docker ps -q --no-trunc --filter label=dokforge.workload=shop-far; }
inside() { # WORKLOAD COMMAND...
	c="$(container "$1" | head -n 1)"
	shift
	[ -n "$c" ] && docker exec "$c" "$@"
}
ledger() { inside shop-ledger sh -c "psql -U \"\$POSTGRES_USER\" -d \"\$POSTGRES_DB\" -tAc \"$1\""; }
reaches_far() { inside shop-web wget -q -T 3 -O /dev/null http://far.shop.internal/; }

# probe asks for the app's page ten times a second and notes each answer.
probe() {
	while [ ! -e "$shm/stop" ]; do
		at="$(date +%s%3N)"
		if page >/dev/null 2>"$shm/err"; then
			echo "$at ok" >>"$shm/probe"
		else
			echo "$at failed $(head -c 200 "$shm/err")" >>"$shm/probe"
		fi
		sleep 0.1
	done
}
# away: the longest time the app did not answer, in milliseconds.
away() {
	awk '$2 == "ok" { if (bad && $1 - bad > max) max = $1 - bad; bad = 0 }
		$2 != "ok" && !bad { bad = $1 }
		{ last = $1 }
		END { if (bad && last - bad + 1 > max) max = last - bad + 1; print max + 0 }' "$shm/probe"
}
report() {
	[ -f "$shm/probe" ] || return 0
	echo "the app answered $(grep -c ' ok$' "$shm/probe") times and failed $(grep -vc ' ok$' "$shm/probe") times; longest away: $(away) ms"
	grep -v ' ok$' "$shm/probe" | head -n 10
}

edge="$(sh deploy/test-address.sh)"
if [ -n "$first" ]; then
	log "--- install $from, which is this code"
	# shellcheck disable=SC2086 # none, or two arguments
	sh deploy/install.sh --binaries "$first" --unsigned --domain "$domain" $edge || fail "install $from"
else
	log "--- install $from from GitHub"
	curl -fsSL -o "$old/install.sh" "$releases/download/$from/install.sh" || fail "download $from's installer"
	# shellcheck disable=SC2086 # none, or two arguments
	sh "$old/install.sh" --version "$from" --domain "$domain" $edge || fail "install $from"
fi
[ "$(running_version)" = "$from" ] || fail "dokd runs $(running_version), not $from"
cp /usr/local/bin/dok-agent "$old/dok-agent"
code="$(cat /var/lib/dokd/setup-code)" || fail "no setup code file"
api POST /api/v1/auth/setup "{\"code\":\"$code\",\"email\":\"ci@example.com\",\"password\":\"correct-horse-battery\"}" >/dev/null || fail "setup"

log "--- a second server"
modprobe wireguard || fail "no WireGuard in this kernel"
echo "DOK_AGENT_MESH_ENDPOINT=172.17.0.1:51820" >>/etc/dokforge/dok-agent.env
systemctl restart dok-agent
docker run -d --privileged --name node2 --hostname node2 -v "$old:/old:ro" -v "$next:/next:ro" docker:dind >/dev/null
retry 60 "node2's Docker never started" on_node2 docker info
on_node2 apk add --no-cache iproute2 util-linux-misc >/dev/null || fail "install iproute2 and nsenter on node2"
token="$(api POST /api/v1/join-tokens '{}' | jq -r .token)"
on_node2 /old/dok-agent join --server 172.17.0.1:7443 --token "$token" --data-dir /var/lib/dok-agent >/dev/null || fail "node2 did not join"
start_agent2() { docker exec -d node2 sh -c "$1 run --data-dir /var/lib/dok-agent >>/var/log/dok-agent.log 2>&1"; }
start_agent2 /old/dok-agent
connected() { [ "$(api GET /api/v1/nodes | jq '[.nodes[] | select(.connected)] | length')" = 2 ]; }
retry 30 "the two servers never connected" connected
node1="$(api GET /api/v1/nodes | jq -r '.nodes[] | select(.hostname != "node2") | .id')"
node2="$(api GET /api/v1/nodes | jq -r '.nodes[] | select(.hostname == "node2") | .id')"

log "--- an app with a folder and a secret, databases, and an app on the other server"
api POST /api/v1/projects '{"name":"shop"}' >/dev/null || fail "create project shop"
api PUT /api/v1/projects/shop/services/ledger "{\"database\":{\"engine\":\"postgres\"},\"pinned_node\":\"$node1\"}" >/dev/null || fail "create shop/ledger"
# One of them open to the internet: how a public database is run is made anew
# each time dokd starts, so a change there would restart it.
api PUT /api/v1/projects/shop/services/docs "{\"database\":{\"engine\":\"mongodb\"},\"pinned_node\":\"$node1\"}" >/dev/null || fail "create shop/docs"
api PUT /api/v1/projects/shop/services/notes "{\"database\":{\"engine\":\"mongodb\"},\"pinned_node\":\"$node1\"}" >/dev/null || fail "create shop/notes"
api PUT /api/v1/projects/shop/services/notes/public '{"enabled":true,"allow":["127.0.0.1/32"]}' >/dev/null || fail "open shop/notes to the internet"
api PUT /api/v1/projects/shop/services/far "{\"image\":\"nginx:1.27-alpine\",\"pinned_node\":\"$node2\"}" >/dev/null || fail "deploy shop/far"
api PUT /api/v1/projects/shop/services/web "{\"image\":\"nginx:1.27-alpine\",\"pinned_node\":\"$node1\",\"health\":{\"path\":\"/\",\"port\":80},\"volumes\":[{\"name\":\"shop-pages\",\"path\":\"/usr/share/nginx/html\"}],\"domains\":[{\"host\":\"web.localhost\",\"port\":80}]}" >/dev/null || fail "deploy shop/web"
retry 90 "shop/web never finished its deploy" deployed web
api PUT /api/v1/projects/shop/services/web/env '{"secrets":{"GREETING":"made-on-the-old-version"}}' >/dev/null || fail "set a secret"
has_greeting() { inside shop-web printenv GREETING | grep -qx made-on-the-old-version; }
retry 60 "shop/web never got its secret" has_greeting
retry 90 "shop/web never finished its second deploy" deployed web
retry 90 "shop/ledger never finished its deploy" deployed ledger
retry 90 "shop/docs never finished its deploy" deployed docs
retry 90 "shop/notes never finished its deploy" deployed notes
retry 90 "shop/far never finished its deploy" deployed far
inside shop-web sh -c 'echo "kept through the upgrade" >/usr/share/nginx/html/index.html' || fail "write a page"
retry 30 "web.localhost never served the page" serves "kept through"
retry 60 "shop/ledger never took a query" ledger "SELECT 1"
ledger "CREATE TABLE entries AS SELECT generate_series(1, 5000) AS n" >/dev/null || fail "fill shop/ledger"
retry 90 "shop/web never reached far.shop.internal" reaches_far
# databases: the containers of the three.
databases() { for d in ledger docs notes; do echo "$d $(container "shop-$d")"; done; }
web="$(container shop-web)" dbs="$(databases)" far="$(far_container)"
[ -n "$web" ] && [ -n "$far" ] && [ "$(echo "$dbs" | awk 'NF == 2' | wc -l)" = 3 ] || fail "an app has no container: $dbs"

log "--- upgrade $from"
probe &
sleep 5
[ "$(away)" = 0 ] || fail "the app failed requests before the upgrade"
/usr/local/bin/dokd upgrade --binaries "$next" --unsigned || fail "$from could not upgrade itself"
to="$("$next/dokd-linux-amd64" -version | awk '{ print $2 }')"
[ "$(running_version)" = "$to" ] || fail "dokd runs $(running_version), not $to"
/usr/local/bin/dok-agent version | grep -q "$to" || fail "this server's agent was not upgraded"
# The new agent replaces the edge proxy only once it has the new image.
caddy="$(sed -n 's/.*DefaultProxyImage *= "\(.*\)"/\1/p' internal/reconcile/proxy.go)"
new_proxy() { [ "$(docker inspect -f '{{.Config.Image}} {{.State.Running}}' dokforge-proxy)" = "$caddy true" ]; }
retry 90 "the edge proxy is not $caddy" new_proxy
retry 30 "web.localhost is not served by the new proxy" serves "kept through"
retry 30 "the two servers did not come back" connected
sleep 15
touch "$shm/stop"
wait
report
[ "$(away)" -le "$most_away" ] || fail "the app was away for $(away) ms"

log "--- nothing was lost, and no app was restarted"
[ "$(container shop-web)" = "$web" ] || fail "the upgrade replaced shop/web's container"
[ "$(databases)" = "$dbs" ] || fail "the upgrade replaced a database's container: $dbs, now $(databases)"
[ "$(far_container)" = "$far" ] || fail "the upgrade replaced shop/far's container"
# shellcheck disable=SC2046 # one argument for each container
[ "$(docker inspect -f '{{.RestartCount}}' "$web" $(echo "$dbs" | awk '{ print $2 }') | sort -u)" = 0 ] || fail "an app was restarted"
[ "$(ledger "SELECT sum(n) FROM entries")" = 12502500 ] || fail "shop/ledger lost rows"
api GET /api/v1/auth/session | grep -q ci@example.com || fail "signed out by the upgrade"
api GET /api/v1/audit/verify | jq -e .ok >/dev/null || fail "the audit log does not check out"

log "--- the new version deploys, on this server and on the one that is still on $from"
api GET /api/v1/nodes | jq -r '.nodes[] | "\(.hostname) \(.agent_version) connected: \(.connected)"'
api GET /api/v1/nodes | jq -e --arg v "$from" '.nodes[] | select(.hostname == "node2") | .agent_version == $v' >/dev/null || fail "node2 does not run $from"
retry 60 "shop/web lost far.shop.internal" reaches_far
api PUT /api/v1/projects/shop/services/web/env '{"env":{"ADDED":"later"}}' >/dev/null || fail "change shop/web"
replaced() { [ -n "$(container shop-web)" ] && [ "$(container shop-web)" != "$web" ] && inside shop-web printenv ADDED | grep -qx later; }
retry 90 "the change to shop/web was never deployed" replaced
retry 90 "shop/web never finished its deploy after the upgrade" deployed web
has_greeting || fail "shop/web lost its secret"
retry 30 "shop/web lost its folder" serves "kept through"
api PUT /api/v1/projects/shop/services/far "{\"image\":\"httpd:2.4-alpine\",\"pinned_node\":\"$node2\"}" >/dev/null || fail "change shop/far"
far_changed() { inside shop-web wget -q -T 3 -O - http://far.shop.internal/ | grep -q "It works"; }
retry 90 "the server on $from never deployed shop/far" far_changed
retry 60 "shop/far never finished its deploy" deployed far

log "--- the other server follows"
far="$(far_container)"
on_node2 pkill -f 'dok-agent run' || fail "stop node2's agent"
sleep 2
start_agent2 /next/dok-agent-linux-amd64
followed() { api GET /api/v1/nodes | jq -e --arg v "$to" '.nodes[] | select(.hostname == "node2") | .connected and .agent_version == $v'; }
retry 60 "node2 never connected with the new agent" followed
sleep 15
[ "$(far_container)" = "$far" ] || fail "the new agent replaced shop/far's container"
retry 60 "shop/web cannot reach node2 on the new version" reaches_far
log "$from became $to: the app was away for $(away) ms, and nothing was lost"

later="$next-later"
if [ ! -d "$later" ]; then
	log "PASS, without upgrades that are cut off: there is no $later"
	exit 0
fi
log "--- upgrades that are cut off"
last="$("$later/dokd-linux-amd64" -version | awk '{ print $2 }')"
work=/var/lib/dokd/upgrade
saving() { [ "$(jq -r .step "$work/status.json")" = "Saving dokd's database" ]; }
at_step() { [ "$(jq -r .step "$work/plan.json")" = "$1" ]; }
# reboot_when FOLDER COMMAND...: upgrades to what the folder holds, and when the
# command says so, kills everything at once, as a power cut does. Then it starts
# what would start with the server.
reboot_when() {
	folder="$1"
	shift
	/usr/local/bin/dokd upgrade --binaries "$folder" --unsigned --skip-backup >/dev/null 2>&1 &
	following=$!
	i=0
	until "$@" 2>/dev/null; do
		i=$((i + 1))
		[ "$i" -lt 6000 ] || fail "the upgrade never came to: $*"
		sleep 0.05
	done
	systemctl kill -s KILL dokd-upgrade dokd 2>/dev/null || true
	systemctl stop dokd-upgrade dokd
	docker rm -f dokforge-upgrade >/dev/null 2>&1 || true
	kill "$following" 2>/dev/null || true
	wait "$following" || true
	log "cut off at: $(jq -c '[.step, .reason]' "$work/plan.json") $(jq -r .step "$work/status.json")"
	systemctl is-enabled --quiet dokd-upgrade || fail "the upgrade would not go on after a reboot"
	systemctl start --no-block dokd dokd-upgrade
}
settled() { jq -e '.state | IN("done", "servers_stopped", "rolled_back", "failed")' "$work/status.json" && [ ! -e "$work/plan.json" ]; }
# ends VERSION STATE: the upgrade ends with that dokd, and all is there.
ends() {
	retry 200 "the upgrade that was cut off never ended" settled
	[ "$(running_version)" = "$1" ] || fail "dokd runs $(running_version), not $1"
	jq -e --arg s "$2" '.state == $s' "$work/status.json" >/dev/null || fail "the upgrade ended as $(jq -c . "$work/status.json"), not $2"
	# It goes a moment after the plan, and nobody waited for the command here.
	retry 15 "the unit of the upgrade was left" test ! -e /etc/systemd/system/dokd-upgrade.service
	retry 30 "the dashboard is not served" api GET /healthz
	api GET /api/v1/projects/shop/services/web >/dev/null || fail "shop/web is gone, or signed out"
	api GET /api/v1/audit/verify | jq -e .ok >/dev/null || fail "the audit log does not check out"
	serves "kept through" || fail "web.localhost is not served"
}
log "--- while the database is saved"
reboot_when "$later" saving
ends "$last" "done"
log "--- and undone by hand"
/usr/local/bin/dokd upgrade undo && fail "dokd upgrade undo did not ask"
/usr/local/bin/dokd upgrade undo --yes || fail "dokd upgrade undo"
ends "$to" rolled_back
log "--- while the new dokd is checked"
reboot_when "$later" at_step check
ends "$last" "done"
log "--- while a broken one is taken back"
broken="$(mktemp -d)"
cat >"$broken/dokd-linux-amd64" <<'SCRIPT'
#!/bin/sh
if [ "${1:-}" = "-version" ]; then echo "dokd v99.0.9-broken (commit test, built now)"; exit 0; fi
[ $# -eq 0 ] || exit 1
docker exec dokforge-postgres psql -q -U dokforge -d dokforge -c "CREATE TABLE IF NOT EXISTS upgrade_canary (x int)" >/dev/null 2>&1
exit 1
SCRIPT
chmod +x "$broken/dokd-linux-amd64"
(cd "$broken" && sha256sum -- * >SHA256SUMS)
reboot_when "$broken" at_step undo
ends "$last" rolled_back
rm -rf "$broken"
docker exec dokforge-postgres psql -q -U dokforge -d dokforge -c "SELECT 1 FROM upgrade_canary" >/dev/null 2>&1 && fail "what the broken release did to the database was kept"
changed() { api PUT /api/v1/projects/shop/services/web/env '{"env":{"ADDED":"last"}}' && inside shop-web printenv ADDED | grep -qx last; }
retry 90 "after the rollback a change no longer reaches the server" changed
log "PASS"

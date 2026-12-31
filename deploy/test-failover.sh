#!/bin/sh
# A Postgres database with a second copy, on four servers, run by CI on a
# fresh Ubuntu runner. The runner is the first server, with the control
# plane; the others are privileged containers with a Docker, an agent and a
# network address of their own. An app saves a row several times a second
# while the servers go through what can happen to them. Every row the
# database said was saved must be there at the end.
# See docs/adr/0109-database-failover.md. Needs root, Docker, jq and free
# ports 80, 443 and 7443.
# Usage: sudo deploy/test-failover.sh DIST
set -eu
dist="$(realpath "${1:?usage: test-failover.sh DIST}")"
domain="failover.localhost"
jar="$(mktemp)"
net=slipway-servers
here=172.30.0.1
db=/api/v1/projects/default/services/db

cleanup() {
	docker rm -f -v srv-2 srv-3 srv-4 >/dev/null 2>&1 || true
	docker network rm "$net" >/dev/null 2>&1 || true
	rm -f "$jar"
}
trap cleanup EXIT

log() { printf '%s %s\n' "$(date +%T)" "$*"; }
fail() {
	echo "FAIL: $*" >&2
	api GET "$db" | jq '{node_id, deploy, status, failover, failover_status}' >&2 || true
	docker logs --tail 15 "$(writer)" >&2 2>&1 || true
	for s in srv-2 srv-3 srv-4; do
		echo "--- $s" >&2
		docker exec "$s" sh -c 'docker ps -a --format "{{.Names}} {{.Status}}"; tail -n 25 /var/log/agent.log
			for c in $(docker ps -aq --filter name=db); do echo "- $c"; docker logs --tail 25 "$c" 2>&1; done' >&2 2>&1 || true
	done
	echo "--- this server" >&2
	docker ps -a --format '{{.Names}} {{.Status}}' >&2 || true
	journalctl -u slipd -u slip-agent --no-pager -n 100 >&2 || true
	exit 1
}
api() {
	if ! api_answer="$(curl --fail-with-body -sS -k -m 60 --resolve "$domain:443:127.0.0.1" -b "$jar" -c "$jar" \
			-H "X-Slipway-Request: 1" -H "Content-Type: application/json" \
			-X "$1" "https://$domain$2" ${3:+--data "$3"})"; then
		printf '%s\n' "$api_answer" >&2 # why
		return 1
	fi
	printf '%s\n' "$api_answer"
}
retry() { # SECONDS DESCRIPTION COMMAND...
	seconds="$1" what="$2"
	shift 2
	began="$(date +%s)"
	until "$@" >/dev/null 2>&1; do
		[ $(($(date +%s) - began)) -lt "$seconds" ] || fail "not within $seconds s: $what"
		sleep 1
	done
	log "$what (after $(($(date +%s) - began)) s)"
}

# server N: starts a container that stands for a server, and joins it.
server() {
	# shellcheck disable=SC1091
	token="$(set -a && . /etc/slipway/slipd.env && set +a && slipd admin join-token)" || fail "no join token"
	docker run -d --privileged --name "srv-$1" --hostname "srv-$1" --network "$net" --ip "172.30.0.1$1" \
		-v "$dist:/dist:ro" -e DOCKER_TLS_CERTDIR= -e TOKEN="$token" --entrypoint sh docker:28-dind -c '
		apk add --no-cache iproute2 iptables util-linux >/dev/null
		rm -f /var/run/docker.pid /var/run/docker/containerd/containerd.pid
		dockerd-entrypoint.sh dockerd --registry-mirror=https://mirror.gcr.io >/var/log/docker.log 2>&1 &
		until docker info >/dev/null 2>&1; do sleep 1; done
		[ -f /var/lib/slip-agent/node.json ] ||
			/dist/slip-agent-linux-amd64 join --server '"$here"':7443 --token "$TOKEN" --data-dir /var/lib/slip-agent || exit 1
		while :; do
			/dist/slip-agent-linux-amd64 run --data-dir /var/lib/slip-agent >>/var/log/agent.log 2>&1
			sleep 3
		done' >/dev/null || fail "start srv-$1"
}
connected() { api GET /api/v1/nodes | jq -e --argjson n "$1" '[.nodes[] | select(.connected)] | length == $n'; }
id_of() { api GET /api/v1/nodes | jq -r --arg h "$1" '.nodes[] | select(.hostname == $h) | .id'; }
main_is() { api GET "$db" | jq -e --arg n "$1" '.node_id == $n'; }
protected() { api GET "$db" | jq -e '.failover.stage == "on" and .failover_status.protected'; }
all_vote() { protected && api GET "$db" | jq -e '[.failover_status.keepers[] | select(.state == "ready")] | length == 3'; }
deployed() { api GET "$db" | jq -e '.deploy.status == "succeeded"'; }

# The app prints each number once the database said it was saved.
writer() { docker ps -q --filter "name=default-writer" | head -n 1; }
saved() { docker logs "$(writer)" 2>/dev/null | sed -n 's/^saved //p'; }
newest() { saved | tail -n 1; }
goes_on() { # that a row is saved now, not one from before
	before="$(newest)"
	sleep 2
	after="$(newest)"
	[ -n "$after" ] && [ "$after" != "$before" ]
}
query() { docker exec "$(writer)" sh -c 'psql -X -v ON_ERROR_STOP=1 -Atqc "$1" "$DATABASE_URL"' sh "$1"; }
rows() { query 'SELECT n FROM kept' >/tmp/rows; }
all_there() { # WHEN
	saved | sort >/tmp/saved
	# Not into sort at once: that hides that the database did not answer, and
	# then every row seems gone.
	retry 30 "the database answers $1" rows
	sort /tmp/rows >/tmp/there
	missing="$(comm -23 /tmp/saved /tmp/there | wc -l)"
	[ "$missing" = 0 ] || fail "$missing rows are gone $1, which the database had said were saved"
	log "all $(wc -l </tmp/saved) rows are there $1"
}

log "--- install"
docker network create --subnet 172.30.0.0/24 --gateway "$here" "$net" >/dev/null
edge="$(sh deploy/test-address.sh)"
# shellcheck disable=SC2086 # none, or two arguments
sh deploy/install.sh --binaries "$dist" --unsigned --domain "$domain" $edge
# The other servers reach this one here, not under a name of its own.
echo "SLIP_AGENT_MESH_ENDPOINT=$here:51820" >>/etc/slipway/slip-agent.env
systemctl restart slip-agent
code="$(cat /var/lib/slipd/setup-code)" || fail "no setup code file"
api POST /api/v1/auth/setup "{\"code\":\"$code\",\"email\":\"ci@example.com\",\"password\":\"correct-horse-battery\"}" >/dev/null ||
	fail "setup"
retry 60 "this server is connected" connected 1
server 2
server 3
retry 180 "three servers are connected" connected 3
one="$(api GET /api/v1/nodes | jq -r '.nodes[] | select(.hostname | startswith("srv-") | not) | .id')"
two="$(id_of srv-2)" three="$(id_of srv-3)"

log "--- a database on srv-2, and an app here that saves rows in it"
api PUT "$db" "{\"database\":{\"engine\":\"postgres\",\"version\":\"17\"},\"pinned_node\":\"$two\"}" >/dev/null || fail "make the database"
retry 180 "the database runs" deployed
# shellcheck disable=SC2016 # for the app's shell
api PUT /api/v1/projects/default/services/writer "$(jq -n --arg node "$one" '{image: "postgres:17", pinned_node: $node,
	env: {DATABASE_URL: "${{db.DATABASE_URL}}", PGCONNECT_TIMEOUT: "3"},
	command: ["bash", "-c", "until psql \"$DATABASE_URL\" -qc \"CREATE TABLE IF NOT EXISTS kept (n int PRIMARY KEY)\"; do sleep 1; done
		n=0; while :; do n=$((n+1)); timeout 60 psql \"$DATABASE_URL\" -v ON_ERROR_STOP=1 -qc \"INSERT INTO kept VALUES ($n)\" && echo \"saved $n\"; sleep 0.3; done"]}')" >/dev/null ||
	fail "make the app"
retry 180 "the app saves rows" goes_on

log "--- a second copy"
api PUT "$db/failover" "{\"second\":\"$three\"}" >/dev/null || fail "turn it on"
retry 900 "the database has its second copy" all_vote
all_there "with the second copy"

log "--- the server of the main copy is lost"
docker kill srv-2 >/dev/null
retry 120 "the app saves rows again" goes_on
retry 60 "slipd knows the new main copy" main_is "$three"
all_there "after the main copy was lost"
docker start srv-2 >/dev/null
retry 300 "the old main copy is in step as the second" all_vote

log "--- a changed setting, one copy at a time"
api PUT "$db" "{\"database\":{\"engine\":\"postgres\",\"version\":\"17\"},\"pinned_node\":\"$three\",\"memory_bytes\":536870912}" >/dev/null || fail "change a setting"
sleep 5
retry 600 "the change is deployed" deployed
retry 300 "both copies are in step after it" all_vote
retry 60 "the app saves rows" goes_on
all_there "after the change"

log "--- the copies change places"
before="$(api GET "$db" | jq -r .node_id)"
api POST "$db/failover/switch" >/dev/null || fail "change places"
changed() { ! main_is "$before"; }
retry 60 "the other copy is the main one" changed
retry 60 "the app saves rows" goes_on
retry 300 "both copies are in step again" all_vote

log "--- the server of the second copy is gone for good, and srv-4 takes its part"
main="$(api GET "$db" | jq -r .node_id)"
if [ "$main" = "$two" ]; then gone=srv-3 lost="$three"; else gone=srv-2 lost="$two"; fi
docker rm -f -v "$gone" >/dev/null
retry 120 "the app saves rows with one copy" goes_on
server 4
retry 180 "three servers are connected again" connected 3
api POST "$db/failover/replace" "{\"lost\":\"$lost\",\"to\":\"$(id_of srv-4)\"}" >/dev/null || fail "replace the server"
retry 900 "srv-4 has the second copy" all_vote
retry 60 "the app saves rows" goes_on
all_there "with the new second copy"

log "--- one copy again"
api DELETE "$db/failover" >/dev/null || fail "turn it off"
# Its container is then replaced by an ordinary one: until that runs, rows are
# still saved in the old one, and for a few seconds in none.
off() { api GET "$db" | jq -e '.failover.stage == "off" and .deploy.status == "succeeded" and .status.state == "running" and .status.current'; }
retry 600 "the database runs alone" off
retry 120 "the app saves rows" goes_on
all_there "at the end"
log "PASS"

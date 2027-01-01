#!/bin/sh
# End-to-end test of leaving a real Dokploy on one server, run by CI (see
# .github/workflows/dokploy.yml and docs/adr/0120, 0124 and 0137). A container
# with systemd is the server. Dokploy's own installer runs in it; its API makes
# apps, a database and a Compose app. Then, with visitors coming all the time:
# install DokForge beside it, move in, copy the data, switch some domains by
# hand, move the other apps over with one press, which is broken off twice, let
# Dokploy clean up, go back and move over again, take over the ports with the
# agent killed halfway, give them back, take them again, restart the server,
# turn Dokploy off, on and off, and delete it. In the end the server has only
# DokForge.
# Needs root, Docker and jq. Downloads Dokploy.
# Usage: sudo deploy/test-dokploy.sh DIST [DOKPLOY_VERSION]
set -eu
dist="$(realpath "${1:?usage: test-dokploy.sh DIST [DOKPLOY_VERSION]}")"
version="${2:-latest}"
here="$(realpath "$(dirname "$0")")"
domain="dokforge.localhost"
work="$(mktemp -d)"
trap 'kill "$(cat "$work/visits.pid" 2>/dev/null)" 2>/dev/null || true; docker rm -f server >/dev/null 2>&1 || true; docker volume rm server-docker >/dev/null 2>&1 || true; rm -rf "$work"' EXIT

on() { docker exec server "$@"; }
step() { echo "--- $(date +%T) $*"; }
fail() {
	echo "FAIL: $*" >&2
	tail -n 30 "$work/visits.log" >&2 2>/dev/null || true
	for h in $domain web.localhost docs.web.localhost docs-web.localhost wiki.localhost; do
		echo "== what a visitor of $h gets" >&2
		curl -sS -k -i --max-time 5 --resolve "$h:443:${ip:-}" "https://$h/" 2>&1 | head -n 14 | cut -c1-200 >&2 || true
	done
	on docker ps -a >&2 || true
	on sh -c 'docker ps -aq | xargs docker inspect --format "{{.Name}} {{.State.Status}} {{json .Mounts}} {{json .NetworkSettings.Networks}}"' 2>&1 | cut -c1-1500 >&2 || true
	on docker service ls >&2 || true
	on sh -c 'tail -n 60 /etc/dokploy/traefik/dynamic/*.yml; cat /var/lib/dok-agent/beside.json*' >&2 || true
	on docker logs --tail 40 dokploy-traefik >&2 || true
	on journalctl -u dokd -u dok-agent --no-pager -n 150 >&2 || true
	exit 1
}
retry() { # TRIES DESCRIPTION COMMAND...
	n="$1" what="$2"
	shift 2
	i=0
	until "$@" >/dev/null 2>&1; do
		i=$((i + 1))
		[ "$i" -lt "$n" ] || fail "$what"
		sleep 1
	done
}
at() { curl -sS -k --max-time 10 --resolve "$1:443:$ip" "https://$1${2:-/}"; }
serves() { at "$1" | grep -qF "$2"; }
api() { # METHOD PATH [BODY]: a request to DokForge's dashboard
	curl --fail-with-body -sS -k --max-time 60 --resolve "$domain:443:$ip" -b "$work/jar" -c "$work/jar" \
		-H "X-Dokforge-Request: 1" -H "Content-Type: application/json" -X "$1" "https://$domain$2" ${3:+--data "$3"}
}
dok() { # PROCEDURE BODY: a request to Dokploy, as its owner
	curl --fail-with-body -sS --max-time 300 -b "$work/dokjar" -c "$work/dokjar" -H "Content-Type: application/json" \
		${key:+-H "x-api-key: $key"} "http://$ip:3000/api/$1" --data "$2" || fail "Dokploy's $1"
}
node() { api GET /api/v1/nodes | jq -e ".nodes[0] | $1"; }
platform() { api GET "/api/v1/nodes/$node/beside/platform" | jq -e "$1"; }
ports() { [ "$(api POST "/api/v1/nodes/$node/beside/ports" "{\"take\":$1}" | jq .beside.moving)" = true ] || fail "ports: $1"; }
settled() { node "(.beside.moving | not) and .beside.ports == $1 and (.beside.failed | not)"; }
change() { # BODY: and wait for it
	out="$(api POST "/api/v1/nodes/$node/beside/platform" "$1")" || fail "$1: $out"
	retry 300 "$1 never ended: $(platform .)" platform '.doing == null or .doing == ""'
	failed="$(platform '.failed // ""' || true)"
	[ "$failed" = '""' ] || fail "$1: $failed"
}
# mine is that all that moved answers, from DokForge.
mine() {
	retry "${1:-60}" "the website does not answer from DokForge" serves web.localhost "first web"
	retry 60 "docs.web does not answer from DokForge" serves docs.web.localhost "first dot"
	retry 60 "docs-web does not answer from DokForge" serves docs-web.localhost "first dash"
	retry 60 "the wiki does not answer from DokForge" serves wiki.localhost "first wiki"
}
# lost FROM: the longest time between two answers in the visitors' log since
# line FROM, in seconds.
lines() { wc -l <"$work/visits.log"; }
longest() {
	tail -n "+$1" "$work/visits.log" | awk '$2 == "ok" { if (last && $1 - last > max) max = $1 - last; last = $1 } END { printf "%d\n", max + 0.5 }'
}

# Nothing here may ask Let's Encrypt for a certificate of a made-up domain.
for name in letsencrypt.org zerossl.com; do
	iptables -I DOCKER-USER -p tcp --dport 443 -m string --algo bm --string "$name" -j REJECT
done
modprobe -a vxlan ip_vs wireguard br_netfilter || true

step "a server"
docker build -q -t dokforge-test-server - >/dev/null <<'EOF'
FROM ubuntu:24.04
RUN apt-get update -q && apt-get install -yq --no-install-recommends systemd systemd-sysv dbus ca-certificates curl jq iproute2 iptables openssl procps kmod cron gnupg gawk >/dev/null \
 && systemctl mask systemd-resolved systemd-networkd systemd-udevd getty.target console-getty.service && rm -rf /var/lib/apt/lists/*
STOPSIGNAL SIGRTMIN+3
CMD ["/sbin/init"]
EOF
docker volume create server-docker >/dev/null
docker run -d --privileged --cgroupns=private --name server --hostname server --tmpfs /run --tmpfs /run/lock \
	-v server-docker:/var/lib/docker -v /lib/modules:/lib/modules:ro -v "$dist:/dist:ro" -v "$here:/deploy:ro" dokforge-test-server >/dev/null
ip="$(docker inspect server --format '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}')"
booted() { case "$(on systemctl is-system-running 2>/dev/null || true)" in running | degraded) ;; *) return 1 ;; esac; }
retry 60 "the server never started" booted
# It is a server, as far as Dokploy's installer can tell.
on rm -f /.dockerenv
on sh -c 'mkdir -p /etc/docker && echo "{\"registry-mirrors\":[\"https://mirror.gcr.io\"]}" >/etc/docker/daemon.json'

step "Dokploy $version"
curl -fsSL --retry 3 https://dokploy.com/install.sh -o "$work/dokploy.sh"
docker cp -q "$work/dokploy.sh" server:/root/dokploy.sh
docker exec -e DOKPLOY_VERSION="$version" -e ADVERTISE_ADDR="$ip" server bash /root/dokploy.sh >"$work/dokploy.log" 2>&1 || { cat "$work/dokploy.log" >&2; fail "Dokploy's installer"; }
retry 240 "Dokploy does not answer" curl -fsS --max-time 5 "http://$ip:3000/api/auth/ok"
# Something else on the server, which neither of the two may touch.
on docker run -d --name other --restart always -v other-data:/data nginx:1.27-alpine >/dev/null

key=""
password="$(openssl rand -hex 12)Aa1!"
dok auth/sign-up/email "{\"name\":\"CI\",\"lastName\":\"Test\",\"email\":\"ci@example.com\",\"password\":\"$password\"}" >/dev/null
project="$(dok project.create '{"name":"Shop","description":""}')"
env="$(echo "$project" | jq -r .environment.environmentId)"
org="$(echo "$project" | jq -r .project.organizationId)"
key="$(dok user.createApiKey "{\"name\":\"ci\",\"rateLimitEnabled\":false,\"metadata\":{\"organizationId\":\"$org\"}}" | jq -r .key)"
[ -n "$key" ] && [ "$key" != null ] || fail "no API key"

app() { # NAME [DOMAIN]: an nginx with its files in a volume
	id="$(dok application.create "{\"name\":\"$1\",\"appName\":\"$1\",\"environmentId\":\"$env\"}" | jq -r .applicationId)"
	dok application.saveDockerProvider "{\"applicationId\":\"$id\",\"dockerImage\":\"nginx:1.27-alpine\",\"username\":\"\",\"password\":\"\",\"registryUrl\":\"\"}" >/dev/null
	dok mounts.create "{\"type\":\"volume\",\"volumeName\":\"$1-files\",\"mountPath\":\"/usr/share/nginx/html\",\"serviceType\":\"application\",\"serviceId\":\"$id\"}" >/dev/null
	[ -z "${2:-}" ] || dok domain.create "{\"host\":\"$2\",\"path\":\"/\",\"port\":80,\"https\":true,\"certificateType\":\"letsencrypt\",\"applicationId\":\"$id\",\"domainType\":\"application\"}" >/dev/null
	dok application.deploy "{\"applicationId\":\"$id\"}" >/dev/null
}
app web web.localhost
app dot docs.web.localhost
app dash docs-web.localhost
app bot
# One that was never deployed, or is stopped.
dok application.create "{\"name\":\"rest\",\"appName\":\"rest\",\"environmentId\":\"$env\"}" >/dev/null
pg="$(dok postgres.create "{\"name\":\"main-db\",\"appName\":\"main-db\",\"databaseName\":\"shop\",\"databaseUser\":\"shop\",\"databasePassword\":\"fakeoldpass\",\"dockerImage\":\"postgres:17\",\"environmentId\":\"$env\"}" | jq -r .postgresId)"
dok postgres.deploy "{\"postgresId\":\"$pg\"}" >/dev/null
file='services:\n  wiki:\n    image: nginx:1.27-alpine\n    restart: unless-stopped\n    volumes:\n      - wiki-files:/usr/share/nginx/html\n      - ../files/notes:/notes\nvolumes:\n  wiki-files: {}\n'
wiki="$(dok compose.create "{\"name\":\"wiki\",\"appName\":\"wiki\",\"environmentId\":\"$env\",\"composeType\":\"docker-compose\",\"composeFile\":\"$file\"}" | jq -r .composeId)"
dok compose.update "{\"composeId\":\"$wiki\",\"sourceType\":\"raw\",\"composeFile\":\"$file\"}" >/dev/null
dok domain.create "{\"host\":\"wiki.localhost\",\"path\":\"/\",\"port\":80,\"https\":true,\"certificateType\":\"letsencrypt\",\"composeId\":\"$wiki\",\"serviceName\":\"wiki\",\"domainType\":\"compose\"}" >/dev/null
dok compose.deploy "{\"composeId\":\"$wiki\"}" >/dev/null

old() { on docker ps --format '{{.ID}} {{.Names}}' | awk -v n="$1" '$2 ~ "^" n "-" && $2 !~ /dokforge/ { print $1; exit }'; }
say() { c="$(old "$1")"; [ -n "$c" ] && on docker exec "$c" sh -c "echo '$2 $1' >/usr/share/nginx/html/index.html"; }
psql_old() { on docker exec "$(old main-db)" psql -h 127.0.0.1 -U shop -d "$1" -v ON_ERROR_STOP=1 -tAc "$2"; }
for s in web dot dash bot wiki; do retry 240 "$s never ran at Dokploy" say "$s" first; done
# It keeps something in a folder of the server too.
on docker exec "$(old wiki)" sh -c 'echo kept >/notes/one'
retry 180 "the database never ran at Dokploy" psql_old shop "SELECT 1"
psql_old shop "CREATE TABLE orders (id int); INSERT INTO orders SELECT generate_series(1, 42)" >/dev/null
psql_old shop "CREATE DATABASE reports" >/dev/null
psql_old reports "CREATE TABLE totals (id int); INSERT INTO totals SELECT generate_series(1, 7)" >/dev/null
mine 120
others="$(on docker ps --format '{{.Names}}' | sort)"

step "visitors come, until the end"
(while :; do
	for h in web docs.web docs-web wiki; do
		if curl -sS -k --max-time 5 --resolve "$h.localhost:443:$ip" "https://$h.localhost/" 2>/dev/null | grep -qE "^(first|second) "; then echo "$(date +%s.%N) ok $h"; else echo "$(date +%s.%N) LOST $h"; fi
	done
	sleep 0.1
done) >"$work/visits.log" &
echo $! >"$work/visits.pid"

step "a look before installing, which changes nothing"
on sh /deploy/install.sh --check --beside dokploy --domain "$domain" --binaries /dist --unsigned >"$work/check.log" 2>&1 || { cat "$work/check.log" >&2; fail "the look finds a problem"; }
cat "$work/check.log"
[ "$(on docker ps --format '{{.Names}}' | sort)" = "$others" ] || fail "the look changed what runs"
on test ! -e /usr/local/bin/dokd || fail "the look installed something"

step "install beside it"
on sh /deploy/install.sh --binaries /dist --unsigned --domain "$domain" --beside dokploy >"$work/install.log" 2>&1 || { tail -n 40 "$work/install.log" >&2; fail "the installer"; }
retry 90 "the dashboard does not answer through Dokploy's proxy" at "$domain" /healthz
api POST /api/v1/auth/setup "{\"code\":\"$(on cat /var/lib/dokd/setup-code)\",\"email\":\"ci@example.com\",\"password\":\"$password\"}" >/dev/null || fail "setup"
retry 60 "the server does not say it is shared" node '.beside.title == "Dokploy" and (.beside.others | index("web.localhost"))'
node="$(node .id | tr -d '"')"

step "move in"
survey="$(api POST /api/v1/move-in "{\"node\":\"$node\",\"key\":\"$key\"}")" || fail "read: $survey"
items="$(echo "$survey" | jq -c '[.projects[0].environments[0].items[] | select(.name != "bot" and .name != "rest") | .id]')"
[ "$(echo "$items" | jq length)" = 5 ] || fail "what it found: $survey"
[ "$(echo "$survey" | jq -c '[.projects[0].environments[0].items[] | select(.stopped) | .name]')" = '["rest"]' ] || fail "what is stopped: $survey"
made="$(api POST "/api/v1/move-in/$(echo "$survey" | jq -r .id)" "{\"project\":$(echo "$survey" | jq .projects[0].id),\"environment\":\"$env\",\"into\":\"shop\",\"items\":$items}")" || fail "make: $made"
echo "$made" | jq -e 'length == 5 and all(.[]; .status == "made")' >/dev/null || fail "made: $made"
running() { api GET "/api/v1/projects/shop/services/$1" | jq -e '.status.state == "running" and .status.current'; }
services="$(api GET /api/v1/projects/shop/services | jq -r '.services[].name')"
echo "$services"
for s in $services; do retry 240 "$s never ran here" running "$s"; done

step "copy the data"
copy() { api GET "/api/v1/projects/shop/services/$1/copy-from" | jq -e "$2"; }
for s in $services; do
	api POST "/api/v1/projects/shop/services/$s/copy-old" >/dev/null || fail "copy $s"
done
for s in $services; do
	retry 240 "the data of $s never came over: $(copy "$s" .)" copy "$s" '.status != "running"'
	copy "$s" '.status == "succeeded"' >/dev/null || fail "copy of $s: $(copy "$s" .)"
done
new_db() { on docker ps --format '{{.ID}} {{.Names}} {{.Image}}' | awk '$2 ~ /dokforge/ && $2 ~ /main-db/ && $3 ~ /postgres/ { print $1; exit }'; }
count() { on docker exec "$(new_db)" psql -h 127.0.0.1 -U shop -d "$1" -tAc "SELECT count(*) FROM $2"; }
data() { [ "$(count shop orders)" = "${orders:-42}" ] && [ "$(count reports totals)" = 7 ]; }
data || fail "the rows did not come over"
new_wiki() { on docker ps --format '{{.ID}} {{.Names}}' | awk '$2 ~ /dokforge/ && $2 ~ /wiki/ { print $1; exit }'; }
notes() { [ "$(on docker exec "$(new_wiki)" cat /notes/one)" = kept ]; }
retry 60 "the folder of the wiki did not come over" notes

step "copy the database again, while something here has a transaction open in it"
in_new() { on docker exec "$@" psql -h 127.0.0.1 -U shop -d shop -v ON_ERROR_STOP=1 -tAc "$sql"; }
sql="DELETE FROM orders WHERE id > 40" && in_new "$(new_db)" >/dev/null
sql="SELECT count(*) FROM orders; SELECT pg_sleep(900)" && in_new -d "$(new_db)"
sleep 3
api POST /api/v1/projects/shop/services/main-db/copy-old >/dev/null || fail "copy the database again"
retry 60 "the copy waits for what has the database open: $(copy main-db .)" copy main-db '.status != "running"'
copy main-db '.status == "succeeded"' >/dev/null || fail "the second copy of the database: $(copy main-db .)"
data || fail "the rows did not come over again"
for s in web dot dash wiki; do say "$s" second; done
retry 30 "the old website does not answer" serves web.localhost "second web"

step "switch the domains, one by one"
from="$(lines)"
for h in docs.web docs-web; do
	# It is stopped while its files are copied.
	retry 90 "the app of $h did not start again after the copy" node ".beside.domains | map(.host) | index(\"$h.localhost\")"
	api POST "/api/v1/nodes/$node/beside/domains" "{\"host\":\"$h.localhost\",\"here\":true}" >/dev/null || fail "switch $h"
	retry 60 "$h never came here" sh -c "curl -sS -k --max-time 5 --resolve $h.localhost:443:$ip https://$h.localhost/ | grep -q ^first"
done
! tail -n "+$from" "$work/visits.log" | grep LOST || fail "visitors were lost while domains were switched"

step "move the others over with one press, broken off twice"
apps="/api/v1/nodes/$node/beside/apps"
# The website uses the database here, so the two go together.
api PUT /api/v1/projects/shop/services/web/env '{"env":{"DATABASE_URL":"postgres://shop:x@main-db:5432/shop"}}' >/dev/null || fail "the website's variables"
moved() { api GET "$apps" | jq -e ".groups[] | select(any(.services[]; .name == \"$1\")) | $2"; }
press() { # SERVICE: move it over
	retry 120 "$1 cannot move: $(moved "$1" .)" moved "$1" '.why == null and (.move == null or .move.finished_at)'
	out="$(api POST "$apps" "{\"project\":\"shop\",\"service\":\"$1\"}")" || fail "move $1: $out"
}
back() { api POST "$apps/back" "{\"project\":\"shop\",\"service\":\"$1\"}" >/dev/null || fail "go back with $1"; }
ends() { # SERVICE STATUS
	retry 300 "the move of $1 never ended" moved "$1" '.move.finished_at'
	moved "$1" ".move.status == \"$2\"" >/dev/null || fail "the move of $1: $(moved "$1" .move)"
}
# gap HOST FROM: the longest time without an answer from it since line FROM.
gap() { tail -n "+$2" "$work/visits.log" | awk -v h="$1" '$3 == h && $2 == "ok" { if (last && $1 - last > max) max = $1 - last; last = $1 } END { printf "%d\n", max + 0.5 }'; }
moved web '[.services[].name] | sort == ["main-db", "web"]' >/dev/null || fail "what goes together: $(moved web .)"
press web
retry 60 "the website never stopped" moved web '.move.stopped_at'
back web
ends web undone
retry 30 "the old website did not come back" serves web.localhost "second web"
# It was still stopping when it was told to start, which must not win later.
sleep 12
serves web.localhost "second web" || fail "the old website stopped after it came back"
[ -n "$(old web)" ] || fail "the old website does not run"
press wiki
retry 60 "the wiki never stopped" moved wiki '.move.stopped_at'
on systemctl restart dokd
retry 90 "the dashboard did not come back" at "$domain" /healthz
retry 60 "nobody saw to the move" moved wiki '.move.finished_at'
ends wiki failed
moved wiki '.move.message | contains("restarted")' >/dev/null || fail "why it failed: $(moved wiki .move)"
retry 30 "the old wiki did not come back" serves wiki.localhost "second wiki"
psql_old shop "INSERT INTO orders VALUES (43)" >/dev/null
new() { on docker ps --format '{{.ID}} {{.Names}}' | awk -v n="$1" '$2 ~ /dokforge/ && $2 ~ "shop-" n { print $1; exit }'; }
move_over() { # Both, and then they say again that they are the ones at DokForge.
	for s in web wiki; do
		from="$(lines)"
		press "$s"
		ends "$s" done
		serves "$s.localhost" "second $s" || fail "$s did not bring what was saved last"
		[ -z "$(old "$s")" ] || fail "the old $s still runs"
		on docker exec "$(new "$s")" sh -c "echo 'first $s' >/usr/share/nginx/html/index.html"
		echo "$s was away for $(gap "$s" "$from") seconds"
		moved "$s" '.here' >/dev/null || fail "$s after the move: $(moved "$s" .)"
	done
}
move_over
orders=43
data || fail "the last order did not come along"
[ -n "$(old main-db)" ] || fail "the old database was stopped"
mine

# Dokploy cleans up each night, and its owner may press these any time.
cleanup() {
	dok settings.cleanStoppedContainers '{}' >/dev/null
	dok settings.cleanAll '{}' >/dev/null
	# Its button for volumes asks for the password; this is what it runs.
	on docker volume prune --all --force >/dev/null
	sleep 15 # It answers before it is done.
}
step "Dokploy cleans up, and starts its proxy again"
cleanup
dok settings.reloadTraefik '{}' >/dev/null
sleep 5
mine
data || fail "a clean-up of Dokploy took the data"

step "go back after that clean-up, and move over again"
for s in web wiki; do
	back "$s"
	ends "$s" undone
	retry 30 "the old $s did not come back" serves "$s.localhost" "second $s"
done
[ "$(on docker exec "$(old wiki)" cat /notes/one)" = kept ] || fail "the old wiki lost its folder"
move_over
mine

step "take over the ports, with the agent killed halfway"
from="$(lines)"
# At different moments: as it begins, and while Dokploy's proxy stops or has stopped.
for after in 1 2 5; do
	ports true
	sleep "$after"
	on systemctl kill -s KILL dok-agent
	sleep 2
	retry 180 "the ports never settled, killed after $after s" node '.connected and .beside and (.beside.moving | not)'
	if node .beside.ports >/dev/null 2>&1; then
		echo "killed after $after s: DokForge has them"
		ports false
		retry 180 "the ports never went back" settled false
	else
		echo "killed after $after s: they went back"
	fi
	mine
done
ports true
retry 180 "DokForge never had the ports" settled true
mine
echo "nobody was served for $(longest "$from") seconds at most"
[ "$(longest "$from")" -le 40 ] || fail "too long without an answer"

step "Dokploy cleans up while its proxy is stopped"
cleanup
mine
data || fail "a clean-up of Dokploy took the data"

step "give the ports back, and take them again"
ports false
retry 180 "the ports never went back" settled false
mine
[ "$(on docker inspect dokploy-traefik --format '{{.State.Running}} {{.HostConfig.RestartPolicy.Name}}')" = "true always" ] || fail "Dokploy's proxy is not as it was"
from="$(lines)"
ports true
retry 180 "DokForge never had the ports again" settled true
mine
echo "nobody was served for $(longest "$from") seconds at most"
[ "$(longest "$from")" -le 20 ] || fail "too long without an answer"

restart() {
	docker restart -t 60 server >/dev/null
	retry 120 "the server never started again" booted
	retry 180 "the dashboard did not come back" node .connected
}
step "the server restarts"
restart
mine 180
retry 60 "the ports changed hands" settled true
data || fail "data is missing after a restart"

step "what Dokploy still has"
platform . | jq -c '.apps[] | {name, service, copied_at, note, running}'
platform '[.apps[] | select(.service == null or .service == "") | .name] | length == 1 and (.[0] | startswith("bot"))' >/dev/null || fail "not only the bot is only there"
platform '[.apps[] | select(.service) | .copied_at] | all' >/dev/null || fail "a copy is not noted"

theirs() { on docker ps --format '{{.Names}}' | grep -v dokforge | grep -vx other || true; }
step "turn Dokploy off, on, and off"
change '{"do":"off"}'
[ -z "$(theirs)" ] || fail "still running: $(theirs)"
mine
change '{"do":"on"}'
retry 180 "Dokploy did not come back" curl -fsS --max-time 5 "http://$ip:3000/api/auth/ok"
retry 120 "its bot did not come back" old bot
mine
change '{"do":"off"}'
restart
[ -z "$(theirs)" ] || fail "a restart brought back: $(theirs)"
mine 180

step "delete it"
volumes="$(platform '([.apps[] | select(.copied_at) | .volumes[]] + [.core[].volumes[]]) | unique')"
change "{\"do\":\"delete\",\"volumes\":$(echo "$volumes" | jq -c .),\"folder\":true}"
mine
retry 60 "the server still says it is shared" node '.beside == null and .former.title == "Dokploy"'
on docker ps -a --format '{{.Names}}'
left="$(on sh -c 'docker ps -a --format "{{.Names}}"; docker network ls --format "{{.Name}}"; docker volume ls -q; docker image ls --format "{{.Repository}}"; ls /etc | sed s,^,/etc/,; ls /etc/systemd/system' | grep -i -e dokploy -e traefik || true)"
[ -z "$left" ] || fail "left behind: $left"
[ "$(on docker info --format '{{.Swarm.LocalNodeState}}')" = inactive ] || fail "the swarm is still there"
if on docker volume inspect web-files >/dev/null 2>&1; then fail "the old data is still there, although it was to go"; fi
on docker volume inspect bot-files other-data >/dev/null || fail "data that nobody asked to delete is gone"
[ "$(on docker inspect other --format '{{.State.Running}}')" = true ] || fail "the other container does not run"

step "only DokForge, after another restart"
restart
mine 180
data || fail "data is missing in the end"
on sh /deploy/install.sh --binaries /dist --unsigned >"$work/again.log" 2>&1 || { tail -n 40 "$work/again.log" >&2; fail "an update of DokForge afterwards"; }
mine 120
kill "$(cat "$work/visits.pid")"
echo "$(grep -c ok "$work/visits.log") visits were answered. Dokploy is gone, and everything it ran is at DokForge."

#!/bin/sh
# End-to-end test of deploy/install.sh, run by CI on a fresh Ubuntu runner:
# install from built binaries, make the owner account with the setup code,
# deploy a container at a domain and reach it through the edge proxy, join a
# second server (Docker in a container) and check the mesh between them, then
# build this repository's test site on one server and run it on the other
# through the builder's registry, build an app without a Dockerfile, deploy
# a Compose file from the repository, apply a dokforge.toml with dok up from
# a folder and eject it, check secrets are sealed and rotate the master key,
# check the audit log, move an app and a database to the other server with
# their files,
# then run the installer again as an upgrade, turn on control-plane backups
# to an S3 server (RustFS), then let dokd upgrade itself: first to a broken
# release, which must roll back with its database, then to DIST-next, which
# must reach this server's agent too. Last, lose this server and restore the
# control plane onto a fresh install from its backup. Needs root, Docker,
# jq, curl, WireGuard in the kernel, free ports 80, 443,
# 7443 and 9000, and BRANCH pushed to GitHub.
# Usage: sudo deploy/test-install.sh DIST BRANCH
set -eu
dist="$(realpath "${1:?usage: test-install.sh DIST BRANCH}")"
branch="${2:?usage: test-install.sh DIST BRANCH}"
repository="https://github.com/${GITHUB_REPOSITORY:-Disdemon/DokForge}"
domain="dokforge.localhost"
arch="$(dpkg --print-architecture)"
jar="$(mktemp)"
dev_jar="$(mktemp)"
trap 'rm -f "$jar" "$dev_jar" deploy/install-older.sh; docker rm -f node2 s3 >/dev/null 2>&1 || true' EXIT

fail() {
	echo "FAIL: $*" >&2
	journalctl -u dokd -u dok-agent --no-pager -n 120 >&2 || true
	if [ -n "${show_build:-}" ]; then
		echo "--- $show_build" >&2
		api GET "$show_build" >&2 || true
	fi
	if docker inspect s3 >/dev/null 2>&1; then
		echo "--- the S3 server" >&2
		docker logs --tail 30 s3 >&2 || true
		make_bucket >&2 || true # what it answers
	fi
	if docker inspect node2 >/dev/null 2>&1; then
		echo "--- node2's agent" >&2
		docker exec node2 tail -n 60 /var/log/dok-agent.log >&2 || true
	fi
	exit 1
}
# api METHOD PATH [BODY]: a request to the dashboard through the edge proxy.
api() {
	if ! api_answer="$(curl --fail-with-body -sS -k --resolve "$domain:443:127.0.0.1" -b "$jar" -c "$jar" \
			-H "X-Dokforge-Request: 1" -H "Content-Type: application/json" \
			-X "$1" "https://$domain$2" ${3:+--data "$3"})"; then
		printf '%s\n' "$api_answer" >&2 # why
		return 1
	fi
	printf '%s\n' "$api_answer"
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
edge="$(sh deploy/test-address.sh)"
# With an older Postgres for DokForge's own data, which an upgrade moves on.
sed 's/^PG_IMAGE=.*/PG_IMAGE="postgres:17.6-trixie"/' deploy/install.sh >deploy/install-older.sh
# shellcheck disable=SC2086 # none, or two arguments
sh deploy/install-older.sh --binaries "$dist" --unsigned --domain "$domain" $edge

echo "--- dashboard through the edge proxy"
api GET /healthz | grep -q ok || fail "no /healthz through Caddy"
code="$(cat /var/lib/dokd/setup-code)" || fail "no setup code file"
[ "$(stat -c %a /var/lib/dokd/setup-code)" = 600 ] || fail "setup code file is not 0600"
api POST /api/v1/auth/setup "{\"code\":\"$code\",\"email\":\"ci@example.com\",\"password\":\"correct-horse-battery\"}" >/dev/null ||
	fail "setup through the dashboard domain"
[ ! -e /var/lib/dokd/setup-code ] || fail "setup code file left after setup"

echo "--- this server joined"
retry 30 "the local node never connected" node_connected
api GET /api/v1/nodes

echo "--- a service at its own domain"
api PUT /api/v1/projects/default/services/web '{"image":"nginx:1.27-alpine","domains":[{"host":"web.localhost","port":80}]}' >/dev/null ||
	fail "deploy"
retry 90 "web.localhost never served nginx" web_serves
api PUT /api/v1/projects/default/services/taken '{"image":"nginx:1.27-alpine","domains":[{"host":"dokforge.localhost","port":80}]}' >/dev/null 2>&1 &&
	fail "a service took the dashboard's domain"

echo "--- a second server"
# Agents tell each other where their WireGuard port is. The other server
# reaches this one at Docker's bridge address.
modprobe wireguard || fail "no WireGuard in this kernel"
echo "DOK_AGENT_MESH_ENDPOINT=172.17.0.1:51820" >>/etc/dokforge/dok-agent.env
systemctl restart dok-agent
docker run -d --privileged --name node2 --hostname node2 -v "$dist:/dist:ro" docker:dind >/dev/null
retry 60 "node2's Docker never started" docker exec node2 docker info
docker exec node2 apk add --no-cache iproute2 util-linux-misc >/dev/null || fail "install iproute2 and nsenter on node2"
token="$(api POST /api/v1/join-tokens '{}' | jq -r .token)"
docker exec node2 "/dist/dok-agent-linux-$arch" join --server 172.17.0.1:7443 --token "$token" \
	--data-dir /var/lib/dok-agent >/dev/null || fail "node2 did not join"
docker exec -d node2 sh -c "/dist/dok-agent-linux-$arch run --data-dir /var/lib/dok-agent >/var/log/dok-agent.log 2>&1"
nodes_connected() { [ "$(api GET /api/v1/nodes | jq '[.nodes[] | select(.connected)] | length')" = 2 ]; }
retry 30 "node2 never connected" nodes_connected
node1="$(api GET /api/v1/nodes | jq -r '.nodes[] | select(.hostname != "node2") | .id')"
node2="$(api GET /api/v1/nodes | jq -r '.nodes[] | select(.hostname == "node2") | .id')"

echo "--- services reach each other by name across servers"
api POST /api/v1/projects '{"name":"shop"}' >/dev/null || fail "create project shop"
api PUT /api/v1/projects/shop/services/db "{\"image\":\"nginx:1.27-alpine\",\"pinned_node\":\"$node2\"}" >/dev/null ||
	fail "deploy shop/db"
api PUT /api/v1/projects/shop/services/app "{\"image\":\"nginx:1.27-alpine\",\"pinned_node\":\"$node1\"}" >/dev/null ||
	fail "deploy shop/app"
# inside WORKLOAD NETWORK COMMAND...: run a command in a workload's container on this
# server, once it is on its environment's mesh network.
inside() {
	w="$1" net="$2"
	shift 2
	c="$(docker ps -q --filter "label=dokforge.workload=$w" --filter "network=$net" | head -n 1)"
	[ -n "$c" ] && docker exec "$c" "$@"
}
fetch() { inside "$1" "$2" wget -q -T 3 -O /dev/null "http://$3/"; }
retry 90 "shop/app never reached db.shop.internal on node2" fetch shop-app dokforge-shop db.shop.internal
fetch shop-app dokforge-shop db || fail "the short name db does not resolve"
retry 60 "default/web never moved onto its mesh network" inside default-web dokforge-default true
web_serves || fail "web.localhost not served on the mesh"

echo "--- other projects cannot reach them"
db_ip="$(docker exec node2 sh -c 'docker inspect -f "{{(index .NetworkSettings.Networks \"dokforge-shop\").IPAddress}}" $(docker ps -q --filter label=dokforge.workload=shop-db)')"
app_ip="$(docker inspect -f '{{(index .NetworkSettings.Networks "dokforge-shop").IPAddress}}' "$(docker ps -q --filter label=dokforge.workload=shop-app)")"
fetch shop-app dokforge-shop "$db_ip" || fail "shop/app cannot reach db at $db_ip"
fetch default-web dokforge-default "$db_ip" && fail "default/web reached shop's db on node2 at $db_ip"
fetch default-web dokforge-default "$app_ip" && fail "default/web reached shop's app on this server at $app_ip"
fetch default-web dokforge-default db.shop.internal && fail "default/web resolved db.shop.internal"
inside default-web dokforge-default wget -q -T 5 -O /dev/null https://example.com/ || fail "default/web cannot reach the internet"

echo "--- apps and builds cannot ask the cloud about the server"
# GitHub's runners are cloud servers themselves: the address answers the server.
metadata=http://169.254.169.254/metadata/instance
curl -s -o /dev/null --max-time 5 "$metadata" || fail "this server gets no answer from the metadata address, so this check proves nothing"
inside default-web dokforge-default wget -T 5 -O /dev/null "$metadata" 2>&1 | grep -qi "refused" ||
	fail "default/web is not refused the metadata address"
docker run --rm nginx:1.27-alpine wget -T 5 -O /dev/null "$metadata" 2>&1 | grep -qi "refused" ||
	fail "a container on Docker's own network, as builds are, is not refused the metadata address"

echo "--- a service with a replica on each server"
api PUT /api/v1/projects/shop/services/echo '{"image":"traefik/whoami:v1.10","domains":[{"host":"echo.localhost","port":80}]}' >/dev/null ||
	fail "deploy shop/echo"
api PUT /api/v1/projects/shop/services/echo/replicas '{"replicas":2}' >/dev/null || fail "scale shop/echo to 2"
echo_running() {
	api GET /api/v1/projects/shop/services/echo |
		jq -e '[.replica_status[] | select(.status.state == "running" and .status.current)] | length == 2' >/dev/null
}
retry 120 "shop/echo never ran two replicas" echo_running
api GET /api/v1/projects/shop/services/echo | jq -e '[.replica_status[].node_id] | unique | length == 2' >/dev/null ||
	fail "both replicas of shop/echo are on one server"
node2_ip="$(docker inspect -f '{{.NetworkSettings.Networks.bridge.IPAddress}}' node2)"
# backends IP: the containers that answer echo.localhost through the proxy at IP.
backends() {
	for _ in 1 2 3 4 5 6 7 8; do
		curl -fsS -k --max-time 5 --resolve "echo.localhost:443:$1" https://echo.localhost/ | sed -n 's/^Hostname: //p'
	done | sort -u | wc -l
}
both() { [ "$(backends "$1")" = 2 ]; }
retry 60 "this server's proxy does not share echo.localhost between both replicas" both 127.0.0.1
retry 60 "node2's proxy does not share echo.localhost between both replicas" both "$node2_ip"

# A deploy reaches both, one at a time.
api PUT /api/v1/projects/shop/services/echo '{"image":"traefik/whoami:v1.10","env":{"WHOAMI_NAME":"v2"},"domains":[{"host":"echo.localhost","port":80}]}' >/dev/null ||
	fail "deploy shop/echo again"
echo_deployed() { api GET /api/v1/projects/shop/services/echo | jq -e '.deploy.number == 2 and .deploy.status == "succeeded"' >/dev/null; }
retry 120 "the second deploy of shop/echo never succeeded" echo_deployed
retry 60 "shop/echo's replicas are not both on the new deploy" echo_running

echo "--- automatic scaling, with visitors all the while"
visits="$(mktemp)" lost="$(mktemp)"
(
	while [ -e "$visits" ]; do
		curl -fsS -k --max-time 5 --resolve echo.localhost:443:127.0.0.1 -o /dev/null https://echo.localhost/ 2>>"$lost" || date +%T >>"$lost"
		sleep 0.2
	done
) &
none_lost() { [ ! -s "$lost" ] || fail "visitors of shop/echo got no answer $1: $(cat "$lost")"; }
# third: how many containers of a third replica there are.
third() {
	{
		docker ps -q --filter label=dokforge.workload=shop-echo-r3
		docker exec node2 docker ps -q --filter label=dokforge.workload=shop-echo-r3
	} | wc -l
}
has_third() { [ "$(third)" -gt 0 ]; }
no_third() { [ "$(third)" -eq 0 ]; }
api PUT /api/v1/projects/shop/services/echo/replicas '{"replicas":3}' >/dev/null || fail "scale shop/echo to 3"
retry 60 "the third replica of shop/echo never ran" has_third
sleep 5
# More than it may have: one gets no more visitors, and then goes.
api PUT /api/v1/projects/shop/services/echo/autoscale '{"min":1,"max":2,"cpu_percent":70}' >/dev/null || fail "scale shop/echo automatically"
api GET /api/v1/projects/shop/services/echo | jq -e '[.replica_status[] | select(.leaving)] | length == 1' >/dev/null ||
	fail "no replica of shop/echo leaves"
retry 60 "the third replica of shop/echo was not removed" no_third
none_lost "while a replica left"
# About five visits a second are more than two replicas should get.
api PUT /api/v1/projects/shop/services/echo/autoscale '{"min":1,"max":3,"requests_per_minute":60}' >/dev/null || fail "scale shop/echo by its requests"
if ! (retry 180 "waiting" has_third) >/dev/null 2>&1; then
	fail "shop/echo got no third replica: $(api GET /api/v1/projects/shop/services/echo | jq -c .autoscale_status)"
fi
sleep 5
none_lost "while a replica was added"
rm -f "$visits"
wait
rm -f "$lost"
api GET '/api/v1/projects/shop/timeline?service=echo' | grep -q 'busy: ' || fail "the timeline does not say why shop/echo scaled"
api DELETE /api/v1/projects/shop/services/echo/autoscale >/dev/null || fail "stop scaling shop/echo automatically"

api PUT /api/v1/projects/shop/services/echo/replicas '{"replicas":1}' >/dev/null || fail "scale shop/echo to 1"
no_second() {
	[ -z "$(docker ps -aq --filter label=dokforge.workload=shop-echo-r2)" ] &&
		[ -z "$(docker exec node2 docker ps -aq --filter label=dokforge.workload=shop-echo-r2)" ]
}
retry 60 "the second replica of shop/echo was not removed" no_second
api DELETE /api/v1/projects/shop/services/echo >/dev/null || fail "remove shop/echo"

echo "--- traffic between apps is counted on both servers"
fetch shop-app dokforge-shop db.shop.internal || fail "shop/app cannot reach db.shop.internal"
between() { api GET '/api/v1/projects/shop/traffic/between?range=1h'; }
counted() { between | jq -e '.uncounted == null and ([.links[] | select(.from == "app" and .to == "db" and .opened > 0 and .sent > 100 and .received > 600)] | length == 1)'; }
if ! (retry 90 "waiting" counted) >/dev/null 2>&1; then
	fail "traffic from shop/app to shop/db was not counted: $(between | jq -c '[.uncounted, (.links | map(del(.counts)))]')"
fi

echo "--- a MongoDB replica set on the mesh"
api PUT /api/v1/projects/shop/services/docs "{\"database\":{\"engine\":\"mongodb\"},\"pinned_node\":\"$node1\"}" >/dev/null ||
	fail "create the MongoDB shop/docs"
# Its URL names the replica set, so the driver connects to the member the
# set lists, docs.shop.internal; a transaction works only in a replica set.
mongo_tx() {
	# $MONGO_URL is the container's, so it expands in there.
	# shellcheck disable=SC2016
	inside shop-docs dokforge-shop sh -c 'mongosh --quiet "$MONGO_URL" --eval "
		const s = db.getMongo().startSession(); s.startTransaction();
		s.getDatabase(\"app\").pets.insertOne({ name: \"rex\" }); s.commitTransaction();
		print(rs.conf().members[0].host)"' | grep -qx 'docs.shop.internal:27017'
}
retry 90 "shop/docs never took a transaction through its MONGO_URL" mongo_tx

echo "--- the server says what system it runs and which updates there are"
system="$(sed -n 's/^PRETTY_NAME="\(.*\)"/\1/p' /etc/os-release)"
looked="$(api POST "/api/v1/nodes/$node1/updates/check")" || fail "looking for system updates on this server"
echo "$looked" | jq -e --arg system "$system" '.name == $system and .control_plane and (.unsupported // "") == "" and (.packages | type) == "array"' >/dev/null ||
	fail "the system updates of $system: $looked"
echo "$looked" | jq -c '{name, kernel, updates, security, docker, automatic, check_error}'

echo "--- a build on one server runs on the other"
api PUT "/api/v1/nodes/$node1/builder" >/dev/null || fail "make this server a builder"
api PUT /api/v1/projects/shop/services/site "{\"git\":{\"repository\":\"$repository\",\"branch\":\"$branch\",\"context\":\"internal/build/testdata/site\"},\"pinned_node\":\"$node2\"}" >/dev/null ||
	fail "create shop/site from git"
site_serves() { inside shop-app dokforge-shop wget -q -T 3 -O - http://site.shop.internal:8080/ | grep -q "built by dokforge"; }
retry 150 "shop/site never served its build from node2" site_serves
docker exec node2 docker image ls --format '{{.Repository}}:{{.Tag}}' | grep -q '^dokforge.local/shop-site:b1-' ||
	fail "node2 does not have the built image under its DokForge name"
for port in 5443 5445; do
	ls "/etc/docker/certs.d/10.240.0.1:$port/client.cert" >/dev/null || fail "no registry trust on the builder for port $port"
	if curl -sk --max-time 5 "https://10.240.0.1:$port/v2/" >/dev/null 2>&1; then
		fail "the registry on port $port answered without a client certificate"
	fi
done
# registry_status SERVER PORT METHOD PATH: what the registry answers a server that shows its own certificate.
docker exec node2 apk add --no-cache curl >/dev/null || fail "install curl on node2"
registry_status() {
	certs=/etc/docker/certs.d/10.240.0.1:5443
	# --cert takes FILE:PASSWORD, so the colon in the path is escaped.
	set -- "$1" curl -s -o /dev/null -w '%{http_code}' --max-time 5 --cacert "$certs/ca.crt" --cert '/etc/docker/certs.d/10.240.0.1\:5443/client.cert' \
		--key "$certs/client.key" -X "$3" "https://10.240.0.1:$2$4"
	if [ "$1" = node2 ]; then docker exec "$@"; else shift && "$@"; fi
}
[ "$(registry_status node2 5443 GET /v2/shop-site/tags/list)" = 200 ] || fail "node2 cannot read the builder's registry"
[ "$(registry_status node2 5443 POST /v2/shop-site/blobs/uploads/)" = 405 ] || fail "node2 may write to the builder's registry"
[ "$(registry_status node2 5445 GET /v2/)" = 000 ] || fail "node2 reaches the side of the registry that writes"
[ "$(registry_status here 5445 POST /v2/shop-site/blobs/uploads/)" = 202 ] || fail "the builder cannot write to its own registry"

echo "--- a repository without a Dockerfile builds with Railpack"
api PUT /api/v1/projects/shop/services/hello "{\"git\":{\"repository\":\"$repository\",\"branch\":\"$branch\",\"context\":\"internal/build/testdata/zero\"}}" >/dev/null ||
	fail "create shop/hello from git"
# It listens on $PORT, which the image sets to 80.
show_build=/api/v1/projects/shop/services/hello/builds/1
hello_serves() { inside shop-app dokforge-shop wget -q -T 3 -O - http://hello.shop.internal/ | grep -q "built by railpack"; }
retry 200 "shop/hello never served its Railpack build on port 80" hello_serves
show_build=

echo "--- a Compose file in the repository deploys as a stack"
api POST /api/v1/projects '{"name":"tools"}' >/dev/null || fail "create project tools"
stack="$(api PUT /api/v1/projects/tools/stacks/demo "{\"git\":{\"repository\":\"$repository\",\"branch\":\"$branch\",\"path\":\"internal/compose/testdata/compose.yaml\"}}")" ||
	fail "deploy the stack tools/demo"
printf '%s\n' "$stack" | jq -e '.services == ["kv", "page", "pg"]' >/dev/null || fail "stack services: $stack"
printf '%s\n' "$stack" | jq -e '[.warnings[] | select(startswith("kv: runs as written"))] | length == 1' >/dev/null ||
	fail "no warning that kv runs without backups: $stack"
api GET /api/v1/projects/tools/services/pg | jq -e '.database.engine == "postgres" and .stack == "demo" and .spec.env.POSTGRES_USER == "postgres"' >/dev/null ||
	fail "tools/pg is not a database the stack made"
show_build=/api/v1/projects/tools/services/page/builds/1
runs() { api GET "/api/v1/projects/tools/services/$1" | jq -e '.status.state == "running" and .status.current'; }
retry 200 "tools/page never ran its build" runs page
retry 90 "tools/pg never ran" runs pg
retry 60 "tools/kv never ran" runs kv
show_build=

echo "--- dok up applies a dokforge.toml and builds the folder it uploads"
token="$(api POST /api/v1/tokens '{"name":"ci"}' | jq -r .token)" || fail "make an API token"
dok() { DOK_TOKEN="$token" "$dist/dok-linux-$arch" --server http://127.0.0.1:7070 "$@"; }
work="$(mktemp -d)"
cp -r internal/build/testdata/site "$work/site"
mkdir "$work/site/node_modules" && echo junk >"$work/site/node_modules/x.js"
printf 'node_modules/\n' >"$work/site/.gitignore"
cat >"$work/dokforge.toml" <<EOT
project = "local"

[services.site]
build = "site"
node = "$node1"
secrets = ["GREETING"]

[databases.cache]
engine = "redis"
EOT
up="$(cd "$work" && dok up 2>&1)" || fail "dok up: $up"
echo "$up"
echo "$up" | grep -q "Uploaded site for site: 3 files" || fail "dok up did not upload site/ without node_modules: $up"
echo "$up" | grep -q "secret GREETING is not set" || fail "no warning about the unset secret: $up"
show_build=/api/v1/projects/local/services/site/builds/1
local_serves() { inside local-site dokforge-local wget -q -T 3 -O - http://127.0.0.1:8080/ | grep -q "built by dokforge"; }
retry 150 "local/site never served the build of its uploaded folder" local_serves
show_build=
again="$(cd "$work" && dok up 2>&1)" || fail "dok up again: $again"
api GET /api/v1/projects/local/services/site/builds | jq -e '.builds | length == 1' >/dev/null ||
	fail "dok up of the same folder built it again"
dok validate -f "$work/dokforge.toml" >/dev/null || fail "dok validate"
dok export --project local | grep -q '^\[databases.cache\]' || fail "dok export lacks the database"
(cd "$work" && dok eject --project local --with-secrets -o eject) || fail "dok eject"
[ -x "$work/eject/backup/backup.sh" ] || fail "backup.sh is not executable"
cp -r "$work/site" "$work/eject/site" # as its note says to
(cd "$work/eject" && docker compose config -q) || fail "the ejected docker-compose.yml is not valid"
rm -rf "$work"

echo "--- secrets are sealed in the database, and survive a key rotation"
[ "$(stat -c %a /etc/dokforge/master.key)" = 600 ] || fail "master.key is not 0600"
sql() { docker exec dokforge-postgres psql -U dokforge -d dokforge -tAc "$1"; }
api PUT /api/v1/projects/local/services/site/env '{"secrets":{"GREETING":"hello-sealed"}}' >/dev/null || fail "set a secret"
[ "$(sql "SELECT count(*) FROM services WHERE jsonb_typeof(secrets) <> 'string'")" = 0 ] || fail "a service's secrets are stored as plain JSON"
sql "SELECT secrets::text, resolved_env::text FROM services" | grep -q hello-sealed && fail "a secret is readable in the database"
# The installer wrote dokd.env; there is nothing to follow here.
# shellcheck disable=SC1091
dokd_keys() { (set -a && . /etc/dokforge/dokd.env && set +a && /usr/local/bin/dokd keys "$@"); }
dokd_keys rotate 2>/dev/null && fail "dokd keys rotate ran while dokd was running"
old_key="$(sha256sum /etc/dokforge/master.key)"
systemctl stop dokd
dokd_keys rotate || fail "dokd keys rotate"
[ "$(sha256sum /etc/dokforge/master.key)" != "$old_key" ] || fail "the key file did not change"
systemctl start dokd
retry 60 "dokd did not start with the rotated key" api GET /healthz
work="$(mktemp -d)"
(cd "$work" && dok eject --project local --with-secrets -o eject) || fail "dok eject after the rotation"
grep -q "=.hello-sealed.$" "$work/eject/.env" || fail "the secret did not read back after the rotation"
rm -rf "$work"

echo "--- the audit log"
dok audit verify || fail "the audit log does not check out after the rotation"
dok audit --action service.env.set --project local | grep -q "local/site" || fail "setting a secret is not in the audit log"
dok audit --action project.eject | grep -q "local" || fail "the eject is not in the audit log"
dok audit export --format json | grep -q hello-sealed && fail "a secret value is in the audit log"
sql "UPDATE audit_log SET actor = 'someone'" 2>/dev/null && fail "the audit log took an update"

echo "--- a shell in a container, and a database's console"
# shellcheck disable=SC2016 # the container's shell does the arithmetic, not this one
[ "$(dok shell web -- sh -c 'echo $((6 * 7))')" = 42 ] || fail "dok shell did not run a command in web"
code=0
dok shell web -- sh -c 'exit 3' || code=$?
[ "$code" = 3 ] || fail "dok shell exited with $code, not the command's 3"
printf 'select 41 + 1 as answer;\n' | dok shell --project tools --console pg | grep -q 42 ||
	fail "the Postgres console did not answer"
dok shell --console web 2>&1 | grep -q "no console" || fail "an app offered a database console"
dok audit --action service.shell.close | grep -q "default/web" || fail "the shell is not in the audit log"

echo "--- an app and a database move to the other server with their files"
api PUT /api/v1/projects/shop/services/files "{\"image\":\"nginx:1.27-alpine\",\"pinned_node\":\"$node1\",\"volumes\":[{\"name\":\"shop-files\",\"path\":\"/usr/share/nginx/html\"}],\"domains\":[{\"host\":\"files.localhost\",\"port\":80}]}" >/dev/null ||
	fail "deploy shop/files"
api PUT /api/v1/projects/shop/services/ledger "{\"database\":{\"engine\":\"postgres\"},\"pinned_node\":\"$node1\"}" >/dev/null ||
	fail "create shop/ledger"
# files_at IP: the page files.localhost answers with through the proxy at IP.
files_at() { curl -fsS -k --max-time 5 --resolve "files.localhost:443:$1" https://files.localhost/; }
retry 90 "files.localhost was never served" files_at 127.0.0.1
# deployed SERVICE: it runs in its newest version, and its deploy is over.
deployed() { api GET "/api/v1/projects/shop/services/$1" | jq -e '.status.state == "running" and .status.current and .deploy.status == "succeeded"'; }
retry 60 "shop/files never finished its deploy" deployed files
retry 90 "shop/ledger never finished its deploy" deployed ledger
# in_app NODE WORKLOAD SCRIPT: run a script in a workload's container on a server.
in_app() {
	on="docker"
	[ "$1" = "$node2" ] && on="docker exec node2 docker"
	c="$($on ps -q --filter "label=dokforge.workload=$2" | head -n 1)"
	[ -n "$c" ] && $on exec "$c" sh -c "$3"
}
# Everything a copy can lose: owners, modes, times, links, odd names, an
# empty folder, and a file larger than any buffer on the way.
# shellcheck disable=SC2016 # the container's shell expands it
in_app "$node1" shop-files 'cd /usr/share/nginx/html && echo "made on the first server" >index.html &&
	mkdir -p "a folder/ü" empty && echo secret >"a folder/ü/key" && chown 1234:2345 "a folder/ü/key" && chmod 600 "a folder/ü/key" &&
	chown 1234:2345 empty && chmod 2750 empty && ln -s index.html link && ln index.html hard &&
	head -c 60000000 /dev/urandom >big && touch -t 202001020304 big && chmod 4755 "a folder"' || fail "write files into shop/files"
print='cd /usr/share/nginx/html && {
	find . -type f -exec stat -c "%n %a %u:%g %s %Y %h" {} + ; find . -type d -exec stat -c "%n %a %u:%g" {} + ;
	find . -type l -exec stat -c "%N %u:%g" {} + ; find . -type f -exec sha256sum {} + ; } | sort'
made="$(in_app "$node1" shop-files "$print")"
[ -n "$made" ] || fail "shop/files has no files"
ledger() { printf '%s\n' "$1" | dok shell --project shop --console ledger; }
ledger_ready() { ledger 'select 41 + 1 as answer;' | grep -q 42; }
retry 60 "shop/ledger's console never answered" ledger_ready
ledger "create table entries (n int); insert into entries select generate_series(1, 5000);" >/dev/null || fail "fill shop/ledger"

# Visitors get the page or the maintenance page all along, never an error.
codes="$(mktemp)"
(while true; do
	curl -s -k -o /dev/null -w '%{http_code}\n' --max-time 10 --resolve files.localhost:443:127.0.0.1 https://files.localhost/ >>"$codes" || true
	sleep 0.2
done) &
watcher=$!
dok move --project shop files node2 || fail "dok move shop/files"
sleep 3
kill "$watcher" 2>/dev/null || true
wait "$watcher" 2>/dev/null || true
seen="$(sort "$codes" | uniq -c)"
rm -f "$codes"
echo "$seen"
echo "$seen" | grep -qvE ' (200|503)$' && fail "a visitor got something else than the page or the maintenance page"
[ "$(in_app "$node2" shop-files "$print")" = "$made" ] || {
	in_app "$node2" shop-files "$print" >&2
	fail "the files on node2 differ from: $made"
}
[ -z "$(docker ps -q --filter label=dokforge.workload=shop-files)" ] || fail "shop/files still runs on the old server"
[ "$(files_at 127.0.0.1)" = "made on the first server" ] || fail "the old server does not pass visitors on"
[ "$(files_at "$node2_ip")" = "made on the first server" ] || fail "node2 does not serve files.localhost"

dok move --project shop ledger node2 || fail "dok move shop/ledger"
retry 30 "shop/ledger's console never answered on node2" ledger_ready
ledger "select 'sum ' || sum(n) from entries;" | grep -q 'sum 12502500' || fail "shop/ledger lost rows in the move"
ledger "insert into entries values (1);" >/dev/null || fail "write to the moved shop/ledger"
# Back again, over the older copy the first server kept.
dok move --project shop ledger "$node1" || fail "move shop/ledger back"
retry 30 "shop/ledger's console never answered back on this server" ledger_ready
ledger "select 'sum ' || sum(n) from entries;" | grep -q 'sum 12502501' || fail "shop/ledger came back with old rows"
# Start on the copy the other server kept, as after losing a server. The files
# of before are then the only ones with the newest row: no move may replace them.
ledger "insert into entries values (100);" >/dev/null || fail "write to shop/ledger once more"
dok move --project shop --use-copy ledger node2 || fail "start shop/ledger on node2's copy"
retry 30 "shop/ledger's console never answered on node2's copy" ledger_ready
ledger "select 'sum ' || sum(n) from entries;" | grep -q 'sum 12502501' || fail "shop/ledger does not use node2's copy"
out="$(dok move --project shop ledger "$node1" 2>&1)" && fail "a move replaced the only copy with the newest row: $out"
echo "$out" | grep -q "may be the only one" || fail "the refused move does not say why: $out"
out="$(dok move --project shop --clean-up ledger 2>&1)" && fail "a clean-up deleted the only copy with the newest row: $out"
dok move --project shop --use-copy ledger "$node1" || fail "start shop/ledger on this server's copy"
retry 30 "shop/ledger's console never answered on this server's copy" ledger_ready
ledger "select 'sum ' || sum(n) from entries;" | grep -q 'sum 12502601' || fail "shop/ledger lost its newest row"

# Files of someone else in the way stop a move before the app does.
api PUT /api/v1/projects/shop/services/stay "{\"image\":\"nginx:1.27-alpine\",\"pinned_node\":\"$node1\",\"volumes\":[{\"name\":\"shop-stay\",\"path\":\"/data\"}]}" >/dev/null ||
	fail "deploy shop/stay"
retry 60 "shop/stay never ran" deployed stay
stay_id="$(docker ps -q --filter label=dokforge.workload=shop-stay)"
stay_volume="$(docker inspect -f '{{range .Mounts}}{{.Name}}{{end}}' "$stay_id")"
docker exec node2 docker run --rm -v "$stay_volume:/data" nginx:1.27-alpine sh -c 'echo theirs >/data/theirs' || fail "make a volume on node2"
out="$(dok move --project shop stay node2 2>&1)" && fail "shop/stay moved over someone else's files: $out"
echo "$out"
echo "$out" | grep -q "with other files in it" || fail "the failed move does not say why"
[ "$(docker ps -q --filter label=dokforge.workload=shop-stay)" = "$stay_id" ] || fail "the refused move touched shop/stay's container"
docker exec node2 docker run --rm -v "$stay_volume:/data" nginx:1.27-alpine cat /data/theirs | grep -q theirs || fail "the refused move deleted someone else's files"

dok move --project shop --clean-up files || fail "clean up after shop/files"
dok move --project shop --clean-up --force ledger || fail "clean up after shop/ledger"
clean() {
	! docker volume ls -q | grep -q shop-files && ! docker exec node2 docker volume ls -q | grep -q ledger &&
		[ "$(files_at 127.0.0.1)" != "made on the first server" ]
}
retry 30 "the old copies were not deleted" clean
[ "$(files_at "$node2_ip")" = "made on the first server" ] || fail "the clean-up took files.localhost down"
ledger_ready || fail "the clean-up took shop/ledger down"
dok audit --action service.move_done | grep -q "shop/production/files" || fail "the move is not in the audit log"
for s in files ledger stay; do api DELETE "/api/v1/projects/shop/services/$s" >/dev/null || fail "remove shop/$s"; done

echo "--- cron jobs: each run in a fresh container, with its output and exit code"
# shellcheck disable=SC2016 # the run's shell does the arithmetic, not this one
dok cron add --schedule '*/5 * * * *' --timezone Europe/Berlin web hello -- sh -c 'echo "cron says $((6 * 7))"' >/dev/null ||
	fail "add a cron job"
dok cron web | grep -q "Europe/Berlin" || fail "the cron job is not listed"
[ "$(dok cron run --wait web hello 2>/dev/null)" = "cron says 42" ] || fail "the cron run did not print its output"
dok cron add --schedule @daily web broken -- sh -c 'echo nope; exit 4' >/dev/null || fail "add a failing cron job"
code=0
dok cron run --wait web broken >/dev/null 2>&1 || code=$?
[ "$code" = 4 ] || fail "dok cron run --wait exited with $code, not the job's 4"
dok cron runs web broken | grep -q failed || fail "the failed run is not in the history"
dok cron logs web broken 2>/dev/null | grep -q nope || fail "the failed run's output was not kept"
if docker ps -aq --filter label=dokforge.cron=true | grep -q .; then
	fail "a cron run's container was left behind"
fi
dok audit --action cron.run | grep -q "default/web" || fail "running a cron job is not in the audit log"
dok cron rm web hello >/dev/null || fail "remove the cron job"
dok cron rm web broken >/dev/null || fail "remove the failing cron job"

echo "--- members"
# as_dev METHOD PATH [BODY]: a request as the Developer; prints its status.
as_dev() {
	curl -sS -k --resolve "$domain:443:127.0.0.1" -b "$dev_jar" -c "$dev_jar" -o /dev/null -w '%{http_code}' \
		-H "X-Dokforge-Request: 1" -H "Content-Type: application/json" \
		-X "$1" "https://$domain$2" ${3:+--data "$3"}
}
temp="$(dok members add --role developer --projects shop dev@example.com | awk '/^  [a-z2-9-]+$/ { print $1 }')"
[ -n "$temp" ] || fail "dok members add printed no temporary password"
[ "$(as_dev POST /api/v1/auth/login "{\"email\":\"dev@example.com\",\"password\":\"$temp\"}")" = 200 ] ||
	fail "the new member cannot sign in"
[ "$(as_dev GET /api/v1/projects)" = 403 ] || fail "a member with a temporary password got past the gate"
[ "$(as_dev POST /api/v1/auth/password "{\"current_password\":\"$temp\",\"password\":\"developer-own-password\"}")" = 200 ] ||
	fail "the member cannot choose their own password"
[ "$(as_dev GET /api/v1/projects/shop/services)" = 200 ] || fail "the Developer cannot see their project"
[ "$(as_dev GET /api/v1/projects/local/services)" = 404 ] || fail "the Developer reaches a project they are not in"
[ "$(as_dev DELETE "/api/v1/nodes/$node2")" = 403 ] || fail "a Developer can remove a server"
[ "$(as_dev GET /api/v1/audit)" = 403 ] || fail "a Developer can read the audit log"
dok audit --action member.add | grep -q "dev@example.com" || fail "adding a member is not in the audit log"
dok members rm dev@example.com >/dev/null || fail "remove the member"
[ "$(as_dev GET /api/v1/projects/shop/services)" = 401 ] || fail "a removed member is still signed in"

echo "--- upgrade"
# With --address, which the upgrade puts in the agent's settings.
sh deploy/install.sh --binaries "$dist" --unsigned --address 127.0.0.1
on_one_address() {
	docker inspect dokforge-proxy |
		jq -e '[.[0].HostConfig.PortBindings[][].HostIp] | length == 3 and all(. == "127.0.0.1")'
}
retry 60 "the edge proxy did not move to the one address" on_one_address
retry 30 "the dashboard is not served on the one address" api GET /healthz
api GET /api/v1/auth/session | grep -q ci@example.com || fail "signed out by the upgrade"
retry 60 "web.localhost not served after the upgrade" web_serves
retry 60 "shop/app lost db.shop.internal after the upgrade" fetch shop-app dokforge-shop db.shop.internal

echo "--- the control plane backs itself up"
s3_key=dokforgeci s3_secret=dokforgeci-secret-key
docker run -d --name s3 -p 127.0.0.1:9000:9000 -e RUSTFS_ACCESS_KEY="$s3_key" -e RUSTFS_SECRET_KEY="$s3_secret" \
	-e RUSTFS_VOLUMES=/data -e RUSTFS_ADDRESS=:9000 rustfs/rustfs:1.0.7 >/dev/null || fail "start the S3 server"
# Ubuntu 22.04's own curl cannot sign a request for S3 as it has to be.
make_bucket() {
	docker run --rm --network host curlimages/curl:8.24.0 -sS --fail-with-body -m 5 \
		--aws-sigv4 "aws:amz:us-east-1:s3" --user "$s3_key:$s3_secret" -X PUT http://127.0.0.1:9000/dokforge
}
retry 60 "the S3 server never made the bucket" make_bucket
api PUT /api/v1/backup-storage "{\"endpoint\":\"http://127.0.0.1:9000\",\"bucket\":\"dokforge\",\"prefix\":\"ci\",\"path_style\":true,\"access_key\":\"$s3_key\",\"secret_key\":\"$s3_secret\"}" >/dev/null ||
	fail "set the backup storage"
show_build=/api/v1/control-plane-backup
recovery_key="$(api POST /api/v1/control-plane-backup/key | jq -r .recovery_key)"
case "$recovery_key" in DFRK1-*) ;; *) fail "no recovery key" ;; esac
cp_backed_up() { api GET /api/v1/control-plane-backup | jq -e '.last_run.ok and (.running // "") == "" and (.backups | length) == 1'; }
retry 90 "the first control-plane backup did not finish" cp_backed_up
show_build=
backups_by() { api GET "/api/v1/audit?action=control_plane.backup" | jq "[.entries[] | select(.details.trigger == \"$1\")] | length"; }
[ "$(backups_by manual)" = 1 ] || fail "turning backups on did not back up, by the audit log"

echo "--- a broken release is rolled back with its database"
next="$dist-next"
[ -x "$next/dokd-linux-$arch" ] || fail "no $next: build dokd, dok-agent and dok there with another version"
running_version() { curl -fsS http://127.0.0.1:7070/api/v1/version | jq -r .version; }
before="$(running_version)"
broken="$(mktemp -d)"
# It says it is a release, changes the database, and never serves.
cat >"$broken/dokd-linux-$arch" <<'SCRIPT'
#!/bin/sh
if [ "${1:-}" = "-version" ]; then echo "dokd v99.0.1-broken (commit test, built now)"; exit 0; fi
[ $# -eq 0 ] || exit 1
docker exec dokforge-postgres psql -q -U dokforge -d dokforge -c "CREATE TABLE IF NOT EXISTS upgrade_canary (x int)" >/dev/null 2>&1
echo "this release is broken" >&2
exit 1
SCRIPT
chmod +x "$broken/dokd-linux-$arch"
(cd "$broken" && sha256sum -- * >SHA256SUMS)
/usr/local/bin/dokd upgrade --binaries "$broken" 2>/dev/null && fail "a release without a signature went through"
/usr/local/bin/dokd upgrade --binaries "$broken" --unsigned && fail "the broken release went through"
journalctl -u dokd-upgrade --no-pager -n 40 || true
[ "$(running_version)" = "$before" ] || fail "dokd is not back on $before"
[ ! -e /var/lib/dokd/upgrade/plan.json ] && [ ! -e /etc/systemd/system/dokd-upgrade.service ] || fail "the rollback left its plan or its unit"
cmp -s /usr/local/bin/dokd "$dist/dokd-linux-$arch" || fail "the old dokd binary is not back"
sql "SELECT 1 FROM upgrade_canary" >/dev/null 2>&1 && fail "the broken release's change to the database was kept"
/usr/local/bin/dokd upgrade status | grep -q "rolled back" || fail "dokd upgrade status does not say it was rolled back"
api GET /api/v1/auth/session | grep -q ci@example.com || fail "signed out by the rollback"
# The old dokd records the rollback once the upgrade step has finished.
rollback_recorded() { dok audit --action dokd.upgrade_rolled_back | grep -q "dokd"; }
retry 30 "the rollback is not in the audit log" rollback_recorded
dok audit verify || fail "the audit log does not check out after the rollback"
retry 60 "web.localhost not served after the rollback" web_serves
rm -rf "$broken"

echo "--- the installer has dokd upgrade itself, then the servers"
out="$(sh deploy/install.sh --binaries "$next" --unsigned 2>&1)" || { echo "$out"; fail "the installer, run again with a newer release"; }
echo "$out"
# Not each step is shown: who waits looks once a second, and some are quicker.
echo "$out" | grep -qF "Upgrade of $before to v99.0.0-test: done" || fail "the installer replaced dokd by itself"
undo="$(/usr/local/bin/dokd upgrade undo 2>&1)" && fail "dokd upgrade undo did not ask"
echo "$undo" | grep -q "upgrade undo --yes" || fail "the installer replaced dokd without a way back: $undo"
[ "$(running_version)" = v99.0.0-test ] || fail "dokd runs $(running_version), not v99.0.0-test"
/usr/local/bin/dok-agent version | grep -q v99.0.0-test || fail "this server's agent was not upgraded"
systemctl is-active --quiet dok-agent || fail "dok-agent is not running after its upgrade"
[ -f /var/lib/dok-agent/upgrade.json ] && fail "the agent upgrade was not confirmed"
systemctl is-active --quiet dok-agent-upgrade-guard.timer && fail "the agent's rollback timer is still set"
[ -e /etc/systemd/system/dok-agent-upgrade-boot.service ] && fail "the agent's guard would start with the server"
pg_image="$(sed -n 's/^PG_IMAGE="\(.*\)"/\1/p' deploy/install.sh)"
[ "$(docker inspect -f '{{.Config.Image}} {{.State.Running}}' dokforge-postgres)" = "$pg_image true" ] || fail "the upgrade did not move DokForge's Postgres to $pg_image"
docker inspect dokforge-postgres-previous >/dev/null 2>&1 && fail "the older Postgres container was left"
dok upgrade | grep -q "dokd v99.0.0-test" || fail "dok upgrade does not show the new version"
dok audit --action dokd.upgrade | grep -q "dokd" || fail "the upgrade is not in the audit log"
dok audit --action server.upgrade | grep -q "dokd" || fail "the agent upgrade is not in the audit log"
[ "$(backups_by upgrade)" = 2 ] || fail "the two upgrades did not each back the control plane up first"
dok audit verify || fail "the audit log does not check out after the upgrade"
api GET /api/v1/auth/session | grep -q ci@example.com || fail "signed out by the self-upgrade"
retry 60 "web.localhost not served after the self-upgrade" web_serves

echo "--- the control plane is restored onto a fresh install"
api PUT /api/v1/projects/local/services/site/env '{"secrets":{"GREETING":"hello-restored"}}' >/dev/null || fail "set a secret"
api POST /api/v1/control-plane-backup/run >/dev/null || fail "back up now"
show_build=/api/v1/control-plane-backup
manual_done() { [ "$(backups_by manual)" = 2 ] && api GET /api/v1/control-plane-backup | jq -e '(.running // "") == ""'; }
retry 90 "Back up now did not finish" manual_done
show_build=
# A change after the backup: node2 takes a newer desired state than the
# backup knows, and must still take the restored control plane's.
api PUT /api/v1/projects/shop/services/late "{\"image\":\"nginx:1.27-alpine\",\"pinned_node\":\"$node2\"}" >/dev/null ||
	fail "deploy shop/late"
on_node2() { docker exec node2 sh -c "docker ps -q --filter label=dokforge.workload=$1" | grep -q .; }
retry 60 "shop/late never ran on node2" on_node2 shop-late
old_master="$(sha256sum </etc/dokforge/master.key)"
old_ca="$(sha256sum </var/lib/dokd/ca.crt)"
# Lose the server: everything of DokForge's here goes, but not node2 or the bucket.
systemctl disable --now dok-agent dokd >/dev/null 2>&1
for c in $(docker ps -aq); do
	case "$(docker inspect -f '{{.Name}}' "$c")" in /s3 | /node2) ;; *) docker rm -f "$c" >/dev/null ;; esac
done
docker volume rm dokforge-postgres >/dev/null
docker network prune -f >/dev/null
ip link del dkf-mesh 2>/dev/null || true
rm -rf /etc/dokforge /var/lib/dokd /var/lib/dok-agent /etc/systemd/system/dokd.service /etc/systemd/system/dok-agent.service
systemctl daemon-reload
# The release running when the backup was made.
bins="$(mktemp -d)"
cp "$next"/*-linux-"$arch" "$bins/"
# shellcheck disable=SC2086 # none, or two arguments
out="$(DOKD_RESTORE_ENDPOINT=http://127.0.0.1:9000 DOKD_RESTORE_BUCKET=dokforge DOKD_RESTORE_PREFIX=ci \
	DOKD_RESTORE_PATH_STYLE=y DOKD_RESTORE_ACCESS_KEY="$s3_key" DOKD_RESTORE_SECRET_KEY="$s3_secret" \
	DOKD_RECOVERY_KEY="$recovery_key" sh deploy/install.sh --binaries "$bins" --unsigned --domain "$domain" $edge --restore 2>&1)" ||
	{ echo "$out"; fail "install --restore"; }
echo "$out"
rm -rf "$bins"
echo "$out" | grep -q "Setup code" && fail "the restored control plane asked to be set up again"
echo "$out" | grep -q "dok nodes remove $node1" || fail "the restore did not say to remove the old server"
echo "$out" | grep -q "dok-agent repoint --server $domain:7443" || fail "the restore did not say how to repoint servers"
[ "$(sha256sum </etc/dokforge/master.key)" = "$old_master" ] || fail "the master key was not restored"
[ "$(sha256sum </var/lib/dokd/ca.crt)" = "$old_ca" ] || fail "the cluster CA was not restored"
[ "$(running_version)" = v99.0.0-test ] || fail "the restored dokd runs $(running_version)"
api GET /api/v1/auth/session | grep -q ci@example.com || fail "signed out by the restore"
work="$(mktemp -d)"
(cd "$work" && dok eject --project local --with-secrets -o eject) || fail "dok eject after the restore"
grep -q "=.hello-restored.$" "$work/eject/.env" || fail "a secret did not read back after the restore"
rm -rf "$work"
dok audit verify || fail "the audit log does not check out after the restore"
node2_back() { api GET /api/v1/nodes | jq -e '.nodes[] | select(.hostname == "node2") | .connected'; }
retry 60 "node2 did not reconnect to the restored control plane" node2_back
late_gone() { ! on_node2 shop-late; }
retry 60 "node2 kept running shop/late, which the restored control plane does not have" late_gone
on_node2 shop-db || fail "node2 stopped shop/db"
docker exec node2 "/dist/dok-agent-linux-$arch" repoint --server 172.17.0.1:7443 --data-dir /var/lib/dok-agent |
	grep -q "already reaches" || fail "dok-agent repoint"
new_local() { api GET /api/v1/nodes | jq -e "[.nodes[] | select(.connected and .hostname != \"node2\")] | length == 1"; }
retry 60 "this server's new agent never connected" new_local
out="$(dok nodes remove "$node1" 2>&1)" && fail "the old server was removed with the only copy of shop/docs"
echo "$out" | grep -q "shop/docs (no backup)" || fail "dok nodes remove does not name what would be lost: $out"
dok nodes remove --delete-data "$node1" || fail "remove the old server"
web_moved() { n="$(api GET /api/v1/projects/default/services/web | jq -r '.node_id // empty')"; [ -n "$n" ] && [ "$n" != "$node1" ]; }
retry 30 "default/web did not move off the old server" web_moved
api GET /api/v1/control-plane-backup | jq -e '.enabled' >/dev/null || fail "backups are not on after the restore"

echo "PASS"

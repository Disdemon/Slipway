#!/bin/sh
# End-to-end test of DokForge beside Dokploy on one server (docs/adr/0120), run
# by CI on a fresh Ubuntu runner. Dokploy itself is not installed: this sets
# up what DokForge meets of it, which is its Traefik with its settings and
# folder, its swarm network, an app and a database as swarm services, and the
# answers of its API. Then: install beside it, move the app and the database
# in, copy their data, switch the domain and back while visitors come, take
# over ports 80 and 443 with the certificates, and give them back.
# Needs root, Docker, jq, python3, openssl, and free ports 80, 443 and 3000.
# Usage: sudo deploy/test-beside.sh DIST
set -eu
dist="$(realpath "${1:?usage: test-beside.sh DIST}")"
domain="dokforge.localhost"
work="$(mktemp -d)"
jar="$work/jar"
trap 'kill "$(cat "$work/api.pid" 2>/dev/null)" "$(cat "$work/visits.pid" 2>/dev/null)" 2>/dev/null || true; rm -rf "$work"' EXIT

fail() {
	echo "FAIL: $*" >&2
	for f in "$work"/*.log /etc/dokploy/traefik/dynamic/*.yml; do
		[ ! -s "$f" ] || { echo "--- $f" >&2; tail -n 40 "$f" >&2; }
	done
	docker logs --tail 40 dokploy-traefik >&2 || true
	docker ps -a >&2 || true
	journalctl -u dokd -u dok-agent --no-pager -n 120 >&2 || true
	exit 1
}
at() { curl -sS -k --max-time 10 --resolve "$1:443:127.0.0.1" "https://$1${2:-/}"; }
# api METHOD PATH [BODY]: a request to the dashboard, through whoever has 443.
api() {
	curl --fail-with-body -sS -k --resolve "$domain:443:127.0.0.1" -b "$jar" -c "$jar" \
		-H "X-Dokforge-Request: 1" -H "Content-Type: application/json" \
		-X "$1" "https://$domain$2" ${3:+--data "$3"}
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
beside() { api GET /api/v1/nodes | jq -e ".nodes[0].beside | $1"; }
serves() { at "$1" | grep -qF "$2"; }
issuer() { openssl s_client -connect 127.0.0.1:443 -servername "$1" </dev/null 2>/dev/null | openssl x509 -noout -issuer | grep -q "$2"; }
copied() { api GET "/api/v1/projects/shop/services/$1/copy-from" | jq -e '.status == "succeeded"'; }

# Nothing here may ask Let's Encrypt for a certificate of a made-up domain.
for name in letsencrypt.org zerossl.com; do
	iptables -I DOCKER-USER -p tcp --dport 443 -m string --algo bm --string "$name" -j REJECT
done

echo "--- a server with Dokploy"
# On some runners another program has port 443 of 127.0.0.2.
publish="" address=""
[ -z "$(sh deploy/test-address.sh)" ] || publish="127.0.0.1:" address="127.0.0.1"
docker swarm init --advertise-addr 127.0.0.1 >/dev/null
docker network create --driver overlay --attachable dokploy-network >/dev/null
dir=/etc/dokploy/traefik
mkdir -p "$dir/dynamic"
cat >"$dir/traefik.yml" <<'EOF'
global:
  sendAnonymousUsage: false
providers:
  swarm:
    exposedByDefault: false
    watch: true
  docker:
    exposedByDefault: false
    watch: true
    network: dokploy-network
  file:
    directory: /etc/dokploy/traefik/dynamic
    watch: true
entryPoints:
  web:
    address: ":80"
  websecure:
    address: ":443"
    http3:
      advertisedPort: 443
    http:
      tls:
        certResolver: letsencrypt
api:
  insecure: true
certificatesResolvers:
  letsencrypt:
    acme:
      email: ci@example.com
      storage: /etc/dokploy/traefik/dynamic/acme.json
      httpChallenge:
        entryPoint: web
EOF
cat >"$dir/dynamic/old-web-a1b2c3.yml" <<'EOF'
http:
  routers:
    old-web-a1b2c3-router-1:
      rule: Host(`web.localhost`)
      service: old-web-a1b2c3-service-1
      entryPoints: [websecure]
      tls: {}
  services:
    old-web-a1b2c3-service-1:
      loadBalancer:
        servers:
          - url: http://old-web-a1b2c3:80
        passHostHeader: true
EOF
# A certificate Dokploy got, for a domain that moves later.
openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -days 89 -subj "/CN=The old certificate" \
	-addext "subjectAltName=DNS:kept.example.com" -keyout "$work/kept.key" -out "$work/kept.crt" 2>/dev/null
jq -n --arg c "$(base64 -w0 "$work/kept.crt")" --arg k "$(base64 -w0 "$work/kept.key")" \
	'{letsencrypt: {Account: null, Certificates: [{domain: {main: "kept.example.com"}, certificate: $c, key: $k, Store: "default"}]}}' >"$dir/dynamic/acme.json"
chmod 600 "$dir/dynamic/acme.json"
docker run -d --name dokploy-traefik --restart always \
	-v "$dir/traefik.yml:/etc/traefik/traefik.yml" -v "$dir/dynamic:$dir/dynamic" -v /var/run/docker.sock:/var/run/docker.sock:ro \
	-p "${publish}80:80" -p "${publish}443:443" -p "${publish}443:443/udp" traefik:v3.6 >/dev/null
docker network connect dokploy-network dokploy-traefik
docker service create -q --name old-web-a1b2c3 --network dokploy-network \
	--mount type=volume,source=old-web-files,target=/usr/share/nginx/html nginx:1.27-alpine >/dev/null
docker service create -q --name old-db-d4e5f6 --network dokploy-network \
	-e POSTGRES_USER=shop -e POSTGRES_PASSWORD=fake-old-pass -e POSTGRES_DB=shop postgres:17 >/dev/null
old() { docker ps -q --filter "label=com.docker.swarm.service.name=$1" | head -n 1; }
say_old() { docker exec "$(old old-web-a1b2c3)" sh -c "echo '$1' >/usr/share/nginx/html/index.html"; }
old_sql() { docker exec "$(old old-db-d4e5f6)" psql -h 127.0.0.1 -U shop -d shop -v ON_ERROR_STOP=1 -c "$1"; }
retry 90 "the old database never started" old_sql "SELECT 1"
old_sql "CREATE TABLE orders (id int); INSERT INTO orders SELECT generate_series(1, 42)" >/dev/null
say_old "first of the old one"
retry 60 "the old app does not answer" serves web.localhost "first of the old one"
cat >"$work/api.py" <<'EOF'
import http.server, json, sys
env = {"env": "", "project": {"env": ""}}
answers = {
    "/api/project.all": [{"projectId": "p1", "name": "Shop", "environments": [{"environmentId": "e1", "name": "production",
        "applications": [{"applicationId": "a1", "name": "web"}], "postgres": [{"postgresId": "d1", "name": "main-db"}]}]}],
    "/api/settings.getDokployVersion": "v0.32.0",
    "/api/application.one?applicationId=a1": {"applicationId": "a1", "name": "web", "appName": "old-web-a1b2c3", "sourceType": "docker",
        "dockerImage": "nginx:1.27-alpine", "replicas": 1, "environment": env,
        "domains": [{"host": "web.localhost", "https": True, "port": 80, "path": "/", "enabled": True}],
        "mounts": [{"type": "volume", "volumeName": "old-web-files", "mountPath": "/usr/share/nginx/html"}]},
    "/api/postgres.one?postgresId=d1": {"postgresId": "d1", "name": "main-db", "appName": "old-db-d4e5f6", "dockerImage": "postgres:17",
        "databaseName": "shop", "databaseUser": "shop", "databasePassword": "fake-old-pass", "environment": env},
}
class H(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        found = self.path in answers and self.headers.get("x-api-key") == "the-key"
        self.send_response(200 if found else 404)
        self.end_headers()
        if found: self.wfile.write(json.dumps(answers[self.path]).encode())
http.server.HTTPServer(("127.0.0.1", 3000), H).serve_forever()
EOF
python3 "$work/api.py" >"$work/api.log" 2>&1 &
echo $! >"$work/api.pid"

echo "--- the installer says what to do, and changes nothing"
if out="$(sh deploy/install.sh --binaries "$dist" --unsigned --domain "$domain" 2>&1)"; then fail "it installed over Dokploy's proxy"; fi
echo "$out" | grep -q -- "--beside dokploy" || fail "no word of --beside: $out"
[ ! -e /usr/local/bin/dokd ] || fail "it installed something"
if out="$(sh deploy/install.sh --binaries "$dist" --unsigned --domain "$domain" --beside coolify 2>&1)"; then fail "it runs beside a Coolify that is not there"; fi

echo "--- install beside it"
sh deploy/install.sh --binaries "$dist" --unsigned --domain "$domain" --beside dokploy
if [ -n "$address" ]; then
	echo "DOK_AGENT_EDGE_ADDRESS=$address" >>/etc/dokforge/dok-agent.env
	systemctl restart dok-agent
fi
retry 60 "the dashboard does not answer through Dokploy's proxy" at "$domain" /healthz
serves web.localhost "first of the old one" || fail "the old app stopped answering"
code="$(cat /var/lib/dokd/setup-code)"
api POST /api/v1/auth/setup "{\"code\":\"$code\",\"email\":\"ci@example.com\",\"password\":\"correct-horse-battery\"}" >/dev/null || fail "setup"
retry 60 "the server does not say it is shared" beside '.title == "Dokploy" and .ports == false and (.others | index("web.localhost"))'
# Not for good: a browser would remember it after the domain went back.
[ "$(curl -s -o /dev/null -w '%{http_code} %{redirect_url}' --resolve "$domain:80:127.0.0.1" "http://$domain/")" = "302 https://$domain/" ] || fail "http does not lead to https"

echo "--- move in"
node="$(api GET /api/v1/nodes | jq -r '.nodes[0].id')"
survey="$(api POST /api/v1/move-in "{\"node\":\"$node\",\"key\":\"the-key\"}")" || fail "read: $survey"
made="$(api POST "/api/v1/move-in/$(echo "$survey" | jq -r .id)" '{"project":"p1","environment":"e1","into":"shop","items":["application:a1","postgres:d1"]}')" || fail "make: $made"
echo "$made" | jq -e 'length == 2 and all(.[]; .status == "made")' >/dev/null || fail "made: $made"
running() { api GET "/api/v1/projects/shop/services/$1" | jq -e '.status.state == "running" and .status.current'; }
retry 180 "the new database never ran" running main-db
retry 180 "the new app never ran" running web
retry 60 "the domain is not listed as going to Dokploy" beside '.domains[] | select(.host == "web.localhost") | .here == false'
serves web.localhost "first of the old one" || fail "the domain moved by itself"

echo "--- copy the data"
for s in main-db web; do
	api POST "/api/v1/projects/shop/services/$s/copy-old" >/dev/null || fail "copy $s"
	retry 180 "the data of $s never came over: $(api GET "/api/v1/projects/shop/services/$s/copy-from")" copied "$s"
done
db="$(docker ps --format '{{.ID}} {{.Names}} {{.Image}}' | awk '/dokforge/ && /main-db/ && /postgres/ { print $1; exit }')"
[ -n "$db" ] || fail "no container of the new database"
[ "$(docker exec "$db" psql -h 127.0.0.1 -U shop -d shop -tAc 'SELECT count(*) FROM orders')" = 42 ] || fail "the orders did not come over"
docker inspect "$db" --format '{{json .NetworkSettings.Networks}}' | grep -q dokploy-network && fail "the new database stayed on Dokploy's network"
say_old "second of the old one"
retry 30 "the old app does not answer" serves web.localhost "second of the old one"

retry 90 "the app did not start again after the copy" beside '.domains[] | select(.host == "web.localhost")'

echo "--- switch, and back, while visitors come"
(while :; do
	at web.localhost >>"$work/visits.log" 2>&1 || echo "LOST" >>"$work/visits.log"
	sleep 0.1
done) &
echo $! >"$work/visits.pid"
switch() { api POST "/api/v1/nodes/$node/beside/domains" "{\"host\":\"web.localhost\",\"here\":$1}" >/dev/null || fail "switch to $1"; }
switch true
retry 60 "visitors never came here" serves web.localhost "first of the old one" # as it was copied
beside '.domains[] | select(.host == "web.localhost") | .here and .switched' >/dev/null || fail "not shown as switched"
switch false
retry 60 "visitors never went back" serves web.localhost "second of the old one"
switch true
retry 60 "visitors never came again" serves web.localhost "first of the old one"
kill "$(cat "$work/visits.pid")"
grep -v " of the old one" "$work/visits.log" && fail "visitors met something else while the domain was switched"
echo "$(wc -l <"$work/visits.log") visits, none lost"

echo "--- a domain Dokploy never had, with its certificate"
api PUT /api/v1/projects/default/services/kept '{"image":"nginx:1.27-alpine","domains":[{"host":"kept.example.com","port":80}]}' >/dev/null || fail "deploy"
retry 120 "a new domain does not come through by itself" serves kept.example.com nginx
issuer kept.example.com "The old certificate" || fail "it has another certificate than Dokploy's"

echo "--- take over the ports"
api POST "/api/v1/nodes/$node/beside/ports" '{"take":true}' | jq -e .beside.moving >/dev/null || fail "take the ports"
retry 120 "the ports never changed hands" beside '.ports and (.moving | not) and (.failed | not)'
[ "$(docker inspect dokploy-traefik --format '{{.State.Running}} {{.HostConfig.RestartPolicy.Name}}')" = "false no" ] || fail "Dokploy's proxy still runs"
retry 60 "the app does not answer" serves web.localhost "first of the old one"
retry 60 "the other app does not answer" serves kept.example.com nginx
issuer kept.example.com "The old certificate" || fail "the certificate did not come along"

echo "--- give them back"
api POST "/api/v1/nodes/$node/beside/ports" '{"take":false}' >/dev/null || fail "give the ports back"
retry 120 "the ports never went back" beside '(.ports | not) and (.moving | not) and (.failed | not)'
[ "$(docker inspect dokploy-traefik --format '{{.State.Running}} {{.HostConfig.RestartPolicy.Name}}')" = "true always" ] || fail "Dokploy's proxy is not as it was"
retry 60 "the switched app does not answer" serves web.localhost "first of the old one"

echo "--- an older Traefik reads the file too"
docker run -d --name traefik2 -v "$dir/dynamic/dokforge.yml:/dynamic/dokforge.yml:ro" traefik:v2.11 --api.insecure --ping --log.level=ERROR \
	--providers.file.directory=/dynamic --entrypoints.web.address=:80 --entrypoints.websecure.address=:443 \
	--certificatesresolvers.letsencrypt.acme.storage=/acme.json --certificatesresolvers.letsencrypt.acme.httpchallenge.entrypoint=web >/dev/null
routers() { docker exec traefik2 wget -qO- http://127.0.0.1:8080/api/http/routers; }
retry 30 "it knows no router" sh -c "docker exec traefik2 wget -qO- http://127.0.0.1:8080/api/http/routers | grep -q dokforge-web-localhost"
routers | jq -e '[.[] | select(.provider == "file")] | length > 0 and all(.[]; .status == "enabled")' >/dev/null || fail "Traefik 2.11: $(routers)"
docker rm -f traefik2 >/dev/null

echo "--- without Dokploy"
if sh deploy/install.sh --binaries "$dist" --unsigned --beside none >/dev/null 2>&1; then fail "it left a proxy that still has the ports"; fi
api POST "/api/v1/nodes/$node/beside/ports" '{"take":true}' >/dev/null || fail "take the ports again"
retry 120 "the ports never changed hands again" beside '.ports and (.moving | not) and (.failed | not)'
docker rm -f dokploy-traefik >/dev/null
sh deploy/install.sh --binaries "$dist" --unsigned --beside none
grep -q BESIDE /etc/dokforge/dok-agent.env && fail "the setting stayed"
alone() { api GET /api/v1/nodes | jq -e '.nodes[0] | .connected and .beside == null'; }
retry 60 "the server still says it is shared" alone
retry 60 "the app does not answer" serves web.localhost "first of the old one"
echo "DokForge ran beside Dokploy, and then without it."

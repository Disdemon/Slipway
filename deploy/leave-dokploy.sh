# shellcheck shell=sh disable=SC2034,SC2154
# What deploy/test-leave.sh has to know about Dokploy.
title=Dokploy
routes=/etc/dokploy/traefik/dynamic
proxy=dokploy-traefik
proxy_restarts=always
# What nothing may be called in the end.
traces='dokploy|traefik'
# Its own names for apps can be read.
bot_title=""
stays=""

answers() { curl -fsS --max-time 5 "http://$ip:3000/api/auth/ok"; }
report() { on docker service ls; }
start_platform() {
	curl -fsSL --retry 3 https://dokploy.com/install.sh -o "$work/dokploy.sh"
	docker cp -q "$work/dokploy.sh" server:/root/dokploy.sh
	docker exec -e DOKPLOY_VERSION="$version" -e ADVERTISE_ADDR="$ip" server bash /root/dokploy.sh >"$work/dokploy.log" 2>&1 || { cat "$work/dokploy.log" >&2; fail "Dokploy's installer"; }
}
dok() { # PROCEDURE BODY: a request to Dokploy, as its owner
	curl --fail-with-body -sS --max-time 300 -b "$work/dokjar" -c "$work/dokjar" -H "Content-Type: application/json" \
		${key:+-H "x-api-key: $key"} "http://$ip:3000/api/$1" --data "$2" || fail "Dokploy's $1"
}
app() { # NAME [DOMAIN]: an nginx with its files in a volume
	id="$(dok application.create "{\"name\":\"$1\",\"appName\":\"$1\",\"environmentId\":\"$env\"}" | jq -r .applicationId)"
	dok application.saveDockerProvider "{\"applicationId\":\"$id\",\"dockerImage\":\"nginx:1.27-alpine\",\"username\":\"\",\"password\":\"\",\"registryUrl\":\"\"}" >/dev/null
	dok mounts.create "{\"type\":\"volume\",\"volumeName\":\"$1-files\",\"mountPath\":\"/usr/share/nginx/html\",\"serviceType\":\"application\",\"serviceId\":\"$id\"}" >/dev/null
	[ -z "${2:-}" ] || dok domain.create "{\"host\":\"$2\",\"path\":\"/\",\"port\":80,\"https\":true,\"certificateType\":\"letsencrypt\",\"applicationId\":\"$id\",\"domainType\":\"application\"}" >/dev/null
	dok application.deploy "{\"applicationId\":\"$id\"}" >/dev/null
}
# make_apps makes what moves later, and the key that may read it.
make_apps() {
	dok auth/sign-up/email "{\"name\":\"CI\",\"lastName\":\"Test\",\"email\":\"ci@example.com\",\"password\":\"$password\"}" >/dev/null
	project="$(dok project.create '{"name":"Shop","description":""}')"
	env="$(echo "$project" | jq -r .environment.environmentId)"
	org="$(echo "$project" | jq -r .project.organizationId)"
	key="$(dok user.createApiKey "{\"name\":\"ci\",\"rateLimitEnabled\":false,\"metadata\":{\"organizationId\":\"$org\"}}" | jq -r .key)"
	[ -n "$key" ] && [ "$key" != null ] || fail "no API key"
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
}

# old is the container of an app, name_of what the server's list calls it, and
# files_of the volume with its files.
old() { on docker ps --format '{{.ID}} {{.Names}}' | awk -v n="$1" '$2 ~ "^" n "-" && $2 !~ /dokforge/ { print $1; exit }'; }
name_of() { echo "$1"; }
files_of() { echo "$1-files"; }

cleanup() {
	dok settings.cleanStoppedContainers '{}' >/dev/null
	dok settings.cleanAll '{}' >/dev/null
	# Its button for volumes asks for the password; this is what it runs.
	on docker volume prune --all --force >/dev/null
	sleep 15 # It answers before it is done.
}
restart_proxy() { dok settings.reloadTraefik '{}' >/dev/null; }

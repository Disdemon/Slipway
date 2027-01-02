# shellcheck shell=sh disable=SC2034,SC2154
# What deploy/test-leave.sh has to know about Coolify.
title=Coolify
routes=/data/coolify/proxy/dynamic
proxy=coolify-proxy
proxy_restarts=unless-stopped
# What nothing may be called in the end.
traces=coolify
# What people call the bot, and what DokForge says at last that still is there.
bot_title=shop/bot
stays="SSH key"

answers() { curl -fsS --max-time 5 "http://$ip:8000/api/health"; }
report() {
	on sh -c 'docker logs --tail 40 coolify; docker exec coolify sh -c "tail -n 60 storage/logs/laravel*.log"; ls -la /data/coolify /data/coolify/*'
	[ -z "${root:-}" ] || for list in applications services databases; do curl -sS --max-time 20 -H "Authorization: Bearer $root" "http://$ip:8000/api/v1/$list" | jq -r '.[] | "\(.name) \(.status)"'; done
	[ -z "$key" ] || curl -sS --max-time 20 -H "Authorization: Bearer $root" "http://$ip:8000/api/v1/deployments/applications/$(name_of web)?take=1" | jq -r '.. | .logs? // empty | fromjson? | .[].output' | tail -n 60
}
start_platform() {
	password_there="$(openssl rand -hex 12)Aa1!"
	[ "$version" != latest ] || version=""
	curl -fsSL --retry 3 https://cdn.coollabs.io/coolify/install.sh -o "$work/coolify.sh"
	docker cp -q "$work/coolify.sh" server:/root/coolify.sh
	# As who signs in over SSH has it: the name that Coolify then uses for itself.
	docker exec -e USER=root -e ROOT_USERNAME=Owner -e ROOT_USER_EMAIL=ci@example.com -e ROOT_USER_PASSWORD="$password_there" -e AUTOUPDATE=false server bash /root/coolify.sh "$version" >"$work/coolify.log" 2>&1 ||
		{ cat "$work/coolify.log" >&2; on sh -c 'tail -n 80 /data/coolify/source/installation-*.log /data/coolify/source/upgrade-*.log' >&2; fail "Coolify's installer"; }
	cat "$work/coolify.log"
}
cool() { # METHOD PATH [BODY]: a request to Coolify's API
	curl --fail-with-body -sS --max-time 300 -H "Authorization: Bearer $root" -H "Content-Type: application/json" -H "Accept: application/json" \
		-X "$1" "http://$ip:8000/api/v1/$2" ${3:+--data "$3"} || fail "Coolify's $1 $2"
}
# token RIGHTS: an API key, as the owner makes one under Keys & Tokens.
token() {
	on docker exec coolify php artisan tinker --execute="echo PHP_EOL.App\\Models\\User::find(0)->createToken('ci', [$1], null, 0)->plainTextToken.PHP_EOL;" | grep -E '^[0-9]+\|' | tail -n 1
}
here_json() { printf '"project_uuid":"%s","environment_name":"production","server_uuid":"%s"' "$project" "$server"; }
app() { # NAME [DOMAIN]: an nginx with its files in a volume
	cool POST applications/dockerimage "{$(here_json),\"name\":\"$1\",\"docker_registry_image_name\":\"nginx\",\"docker_registry_image_tag\":\"1.27-alpine\",\"ports_exposes\":\"80\",\"autogenerate_domain\":false${2:+,\"domains\":\"https://$2\"}}" >"$work/made"
	id="$(jq -r .uuid "$work/made")"
	echo "$id" >"$work/uuid-$1"
	cool POST "applications/$id/storages" "{\"type\":\"persistent\",\"name\":\"$1-files\",\"mount_path\":\"/usr/share/nginx/html\"}" >/dev/null
	[ "$1" = rest ] || cool POST "deploy?uuid=$id" >/dev/null
}
# all_seen is that Coolify knows that all but the one that was never deployed
# run. It looks about once a minute.
all_seen() {
	for list in applications services databases; do cool GET "$list"; done |
		jq -es 'add | length == 7 and all(.[]; .name == "rest" or (.status | startswith("running")))'
}
# make_apps makes what moves later, and the key that may read it.
make_apps() {
	on docker exec coolify php artisan tinker --execute="App\\Models\\InstanceSettings::find(0)->update(['is_api_enabled' => true]);"
	root="$(token "'root'")"
	key="$(token "'read', 'read:sensitive'")"
	[ -n "$root" ] && [ -n "$key" ] || fail "no API key"
	retry 180 "Coolify's proxy never ran" on sh -c 'docker inspect coolify-proxy --format "{{.State.Running}}" | grep -q true'
	server="$(cool GET servers | jq -r '.[0].uuid')"
	project="$(cool POST projects '{"name":"Shop"}' | jq -r .uuid)"
	app web web.localhost
	app dot docs.web.localhost
	app dash docs-web.localhost
	app bot
	# One that was never deployed, or is stopped.
	app rest
	cool POST databases/postgresql "{$(here_json),\"name\":\"main-db\",\"image\":\"postgres:17\",\"postgres_user\":\"shop\",\"postgres_password\":\"fakeoldpass\",\"postgres_db\":\"shop\",\"instant_deploy\":true}" | jq -r .uuid >"$work/uuid-main-db"
	file="$(printf 'services:\n  wiki:\n    image: nginx:1.27-alpine\n    volumes:\n      - wiki-files:/usr/share/nginx/html\n      - ./notes:/notes\nvolumes:\n  wiki-files: {}\n' | base64 -w0)"
	cool POST services "{$(here_json),\"name\":\"wiki\",\"docker_compose_raw\":\"$file\",\"urls\":[{\"name\":\"wiki\",\"url\":\"https://wiki.localhost\"}],\"instant_deploy\":true}" | jq -r .uuid >"$work/uuid-wiki"
	retry 240 "Coolify never saw all of them run" all_seen
}

# old is the container of an app, name_of what the server's list calls it, and
# files_of the volume with its files.
name_of() { cat "$work/uuid-$1"; }
old() { on docker ps --format '{{.ID}} {{.Names}}' | awk -v n="$(name_of "$1")" 'index($2, n) && $2 !~ /dokforge/ { print $1; exit }'; }
files_of() { echo "$(name_of "$1")-$1-files"; }

cleanup() {
	cool POST "servers/$server/docker-cleanup/run" '{"delete_unused_volumes":true,"delete_unused_networks":true}' >/dev/null
	sleep 30 # It answers before it has begun.
}
restart_proxy() {
	cool POST "servers/$server/proxy/restart" >/dev/null
	sleep 30
}

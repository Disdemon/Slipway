#!/bin/sh
# End-to-end test of install.sh --check and --remove, run by CI on a fresh
# Ubuntu runner: a server with somebody else's container and volume is looked
# at (nothing may change), gets DokForge and an app with files, loses DokForge
# again (all but the data is as it was), gets it back with that data, shares
# the server with a stand-in for Dokploy's proxy whose ports DokForge has (they
# must go back), and at last loses DokForge with its data.
# Needs root, Docker, jq, curl, setsid and free ports 80, 443 and 7443.
# Usage: sudo deploy/test-remove.sh DIST
set -eu
dist="$(realpath "${1:?usage: test-remove.sh DIST}")"
domain="dokforge.localhost"
work="$(mktemp -d)"
jar="$work/jar"
trap 'rm -rf "$work"' EXIT

fail() {
	echo "FAIL: $*" >&2
	for f in "$work"/*.log; do
		[ ! -s "$f" ] || { echo "--- $f" >&2; tail -n 60 "$f" >&2; }
	done
	docker ps -a >&2 || true
	journalctl -u dokd -u dok-agent --no-pager -n 120 >&2 || true
	exit 1
}
at() { curl -sS -k --max-time 10 --resolve "$1:443:127.0.0.1" "https://$1${2:-/}"; }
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
		sleep 2
	done
}
serves() { at "$1" | grep -qF "$2"; }

# What is on this server. Volumes with no name are left out: Docker makes them
# for images that ask for one, and a replaced proxy leaves some behind.
volumes() { docker volume ls -q | grep -vE '^[0-9a-f]{64}$' | sort; }
others() {
	echo "## containers"
	docker ps -a --format '{{.Names}} {{.State}}' | sort
	echo "## networks"
	docker network ls --format '{{.Name}}' | sort
	echo "## firewall"
	iptables-save | grep '^-A' | sort
	echo "## interfaces"
	ip -o link | awk -F': ' '{ sub(/@.*/, "", $2); print $2 }' | grep -v '^veth' | sort
	# Scopes are what somebody runs just now, such as the log collector of the
	# machines at GitHub. DokForge makes none.
	echo "## units"
	systemctl list-unit-files --no-legend | grep -v " generated" | awk '$1 !~ /\.scope$/ { print $1, $2 }' | sort
}
snapshot() { # NAME
	others >"$work/$1.others"
	volumes >"$work/$1.volumes"
}
same_others() { # NAME NAME
	diff "$work/$1.others" "$work/$2.others" >&2 || fail "the server is not as it was ($1, $2)"
}
no_dokforge() {
	if iptables-save | grep -q DOKFORGE; then fail "a firewall chain of DokForge is left"; fi
	if ip -o link | grep -q ': dkf'; then fail "a network interface of DokForge is left"; fi
	for f in /usr/local/bin/dokd /usr/local/bin/dok-agent /usr/local/bin/dok \
		/etc/systemd/system/dokd.service /etc/systemd/system/dok-agent.service; do
		[ ! -e "$f" ] || fail "$f is left"
	done
	[ -z "$(find /etc/docker/certs.d -name .dokforge 2>/dev/null)" ] || fail "a registry certificate of DokForge is left"
}
foreign_untouched() {
	[ "$(docker exec not-ours cat /data/mine)" = "not yours" ] || fail "somebody else's volume was touched"
}

echo "--- a server with something else on it"
edge="$(sh deploy/test-address.sh)"
publish=""
[ -z "$edge" ] || publish="127.0.0.1:"
# A name like DokForge's, which must not be enough to delete it.
docker volume create dokforge-not-ours >/dev/null
docker run -d --name not-ours -v dokforge-not-ours:/data nginx:1.27-alpine >/dev/null
docker exec not-ours sh -c 'echo "not yours" >/data/mine'
snapshot before

echo "--- --check changes nothing"
# shellcheck disable=SC2086 # none, or two arguments
sh deploy/install.sh --check --binaries "$dist" --unsigned --domain "$domain" $edge >"$work/check.log" 2>&1 ||
	fail "--check found a problem"
cat "$work/check.log"
snapshot checked
same_others before checked
diff "$work/before.volumes" "$work/checked.volumes" >&2 || fail "--check changed the volumes"
for d in /etc/dokforge /var/lib/dokd /var/lib/dok-agent; do
	[ ! -e "$d" ] || fail "--check made $d"
done

install_dokforge() { # ARGUMENT...
	# shellcheck disable=SC2086 # none, or two arguments
	sh deploy/install.sh --binaries "$dist" --unsigned --domain "$domain" $edge "$@" >"$work/install.log" 2>&1 ||
		fail "install $*"
}

echo "--- install, and an app with files"
install_dokforge
code="$(cat /var/lib/dokd/setup-code)"
api POST /api/v1/auth/setup "{\"code\":\"$code\",\"email\":\"ci@example.com\",\"password\":\"correct-horse-battery\"}" >/dev/null || fail "setup"
deploy='{"image":"nginx:1.27-alpine","volumes":[{"name":"web-files","path":"/usr/share/nginx/html"}],"domains":[{"host":"web.localhost","port":80}]}'
retry 30 "the deploy was not taken" api PUT /api/v1/projects/default/services/web "$deploy"
retry 90 "web.localhost never served" serves web.localhost nginx
app="$(docker ps -q --filter label=dokforge.workload=default-web | head -n 1)"
[ -n "$app" ] || fail "no container of the app"
docker exec "$app" sh -c 'echo "kept through it all" >/usr/share/nginx/html/index.html'
retry 30 "the app does not serve its file" serves web.localhost "kept through it all"

echo "--- without --yes and without a terminal, nothing happens"
if setsid -w sh deploy/install.sh --remove </dev/null >"$work/asked.log" 2>&1; then fail "--remove went on unasked"; fi
grep -q -- --yes "$work/asked.log" || fail "no word of --yes"
serves web.localhost "kept through it all" || fail "--remove without --yes stopped something"

echo "--- remove"
sh deploy/install.sh --remove --yes >"$work/remove.log" 2>&1 || fail "--remove"
cat "$work/remove.log"
snapshot removed
same_others before removed
no_dokforge
foreign_untouched
[ -z "$(comm -23 "$work/before.volumes" "$work/removed.volumes")" ] || fail "a volume that was there before is gone"
kept="$(comm -13 "$work/before.volumes" "$work/removed.volumes")"
for v in dokforge-postgres dokforge-default-web-files; do
	echo "$kept" | grep -qx "$v" || fail "the data in $v was not kept"
done
for item in $kept /etc/dokforge /var/lib/dokd /var/lib/dok-agent; do
	grep -qxF -e "  $item" "$work/remove.log" || fail "the output does not name $item"
done
[ -f /etc/dokforge/master.key ] || fail "the master key is gone"

echo "--- remove again"
sh deploy/install.sh --remove --yes >"$work/again.log" 2>&1 || fail "--remove a second time"
snapshot again
same_others removed again
diff "$work/removed.volumes" "$work/again.volumes" >&2 || fail "removing again changed the volumes"

echo "--- install again, on the data that was kept"
install_dokforge
retry 90 "the app did not come back with its file" serves web.localhost "kept through it all"

echo "--- with the ports of another platform's proxy"
sh deploy/install.sh --remove --yes >"$work/remove2.log" 2>&1 || fail "--remove"
# A stand-in: DokForge knows Dokploy's proxy by its name.
mkdir -p /etc/dokploy/traefik/dynamic
docker network create dokploy-network >/dev/null
docker run -d --name dokploy-traefik --restart always -p "${publish}80:80" -p "${publish}443:80" nginx:1.27-alpine >/dev/null
docker network connect dokploy-network dokploy-traefik
sh deploy/install.sh --binaries "$dist" --unsigned --beside dokploy >"$work/install.log" 2>&1 || fail "install beside it"
retry 60 "the agent never wrote its file for the other proxy" test -f /etc/dokploy/traefik/dynamic/dokforge.yml
dok-agent ports take || fail "dok-agent ports take"
retry 90 "DokForge never had the ports" serves web.localhost "kept through it all"
sh deploy/install.sh --remove --yes >"$work/giveback.log" 2>&1 || fail "--remove with the ports"
cat "$work/giveback.log"
[ "$(docker inspect --format '{{.State.Running}} {{.HostConfig.RestartPolicy.Name}}' dokploy-traefik)" = "true always" ] ||
	fail "the other proxy is not as it was"
curl -fsS --max-time 10 http://127.0.0.1/ | grep -q nginx || fail "the other proxy does not answer"
[ ! -e /etc/dokploy/traefik/dynamic/dokforge.yml ] || fail "DokForge's file is still in the other proxy's folder"
docker rm -f dokploy-traefik >/dev/null
docker network rm dokploy-network >/dev/null
rm -rf /etc/dokploy/traefik

echo "--- remove with the data"
install_dokforge --beside none
retry 90 "the app did not come back with its file" serves web.localhost "kept through it all"
sh deploy/install.sh --remove --delete-data --yes >"$work/delete.log" 2>&1 || fail "--remove --delete-data"
cat "$work/delete.log"
snapshot deleted
same_others before deleted
no_dokforge
foreign_untouched
diff "$work/before.volumes" "$work/deleted.volumes" >&2 || fail "the volumes are not those from before"
for d in /etc/dokforge /var/lib/dokd /var/lib/dok-agent; do
	[ ! -e "$d" ] || fail "$d is left"
done
sh deploy/install.sh --remove --delete-data --yes >/dev/null 2>&1 || fail "removing what is gone"
docker rm -f not-ours >/dev/null
docker volume rm dokforge-not-ours >/dev/null
echo "DokForge came and went, and left the server as it was."

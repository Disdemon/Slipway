#!/bin/sh
# Chaos tests, run by CI on a fresh Ubuntu runner: install Slipway from built
# binaries, run two apps behind the edge proxy and probe both several times a
# second, then break things around them: kill slipd during a deploy, cut slipd
# off from the agent while a change is made, fill the disk, and run an app that
# takes all the memory and one that never stops logging. Not one probe
# may fail, and everything must come back on its own. Needs root, Docker, jq,
# iptables and free ports 80, 443 and 7443.
# Usage: sudo deploy/test-chaos.sh DIST
set -eu
dist="$(realpath "${1:?usage: test-chaos.sh DIST}")"
domain="chaos.localhost"
jar="$(mktemp)"
# Probe results live in memory, so they are written while the disk is full.
shm="$(mktemp -d /dev/shm/chaos.XXXXXX)"
fill_dir=/var/lib/slipway-chaos-fill
# Both directions: to slipd's agent port, and slipd's pushes back.
cut_to="INPUT -i lo -p tcp --dport 7443 -j DROP"
cut_from="INPUT -i lo -p tcp --sport 7443 -j DROP"

cleanup() {
	touch "$shm/stop"
	# shellcheck disable=SC2086
	iptables -D $cut_to 2>/dev/null || true
	# shellcheck disable=SC2086
	iptables -D $cut_from 2>/dev/null || true
	rm -rf "$fill_dir" "$jar"
	sleep 1
	rm -rf "$shm"
}
trap cleanup EXIT

log() { printf '%s %s\n' "$(date +%T)" "$*"; }
fail() {
	echo "FAIL: $*" >&2
	report >&2 || true
	journalctl -u slipd -u slip-agent --no-pager -n 120 >&2 || true
	df -h / >&2 || true
	exit 1
}
# api METHOD PATH [BODY]: a request to the dashboard through the edge proxy.
api() {
	if ! api_answer="$(curl --fail-with-body -sS -k -m 10 --resolve "$domain:443:127.0.0.1" -b "$jar" -c "$jar" \
			-H "X-Slipway-Request: 1" -H "Content-Type: application/json" \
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
serves() { # HOST TEXT
	curl -fsS -k -m 2 --resolve "$1:443:127.0.0.1" "https://$1/" | grep -q "$2"
}
slipd_up() { curl -fsS -m 2 -o /dev/null http://127.0.0.1:7070/healthz; }
node_connected() { api GET /api/v1/nodes | jq -e '.nodes | length == 1 and .[0].connected'; }
deployed() { [ "$(api GET /api/v1/projects/default/services/moving | jq -r .deploy.status)" = succeeded ]; }
moving() { # IMAGE: deploy the moving app with another image
	api PUT /api/v1/projects/default/services/moving \
		"{\"image\":\"$1\",\"domains\":[{\"host\":\"moving.localhost\",\"port\":80}]}" >/dev/null
}

# probe NAME HOST: GET https://HOST/ five times a second until told to stop,
# counting the answers and noting every failure.
probe() {
	while [ ! -e "$shm/stop" ]; do
		if curl -fsS -k -m 2 -o /dev/null --resolve "$2:443:127.0.0.1" "https://$2/" 2>"$shm/$1.err"; then
			echo >>"$shm/$1.ok"
		else
			printf '%s %s\n' "$(date +%T.%3N)" "$(head -c 200 "$shm/$1.err")" >>"$shm/$1.fail"
		fi
		sleep 0.2
	done
}
count() { if [ -f "$1" ]; then wc -l <"$1"; else echo 0; fi; }
report() {
	for p in steady moving; do
		echo "$p: $(count "$shm/$p.ok") answered, $(count "$shm/$p.fail") failed"
		[ ! -s "$shm/$p.fail" ] || head -n 20 "$shm/$p.fail"
	done
}
# probes_ok WHEN: no probe has failed so far.
probes_ok() {
	for p in steady moving; do
		[ ! -s "$shm/$p.fail" ] || fail "$p failed requests $1"
	done
	log "no failed requests $1 ($(count "$shm/steady.ok") + $(count "$shm/moving.ok") answered)"
}

log "--- install"
edge="$(sh deploy/test-address.sh)"
# shellcheck disable=SC2086 # none, or two arguments
sh deploy/install.sh --binaries "$dist" --unsigned --domain "$domain" $edge
code="$(cat /var/lib/slipd/setup-code)" || fail "no setup code file"
api POST /api/v1/auth/setup "{\"code\":\"$code\",\"email\":\"ci@example.com\",\"password\":\"correct-horse-battery\"}" >/dev/null ||
	fail "setup"
retry 30 "the local node never connected" node_connected

log "--- two apps, probed through the edge proxy"
api PUT /api/v1/projects/default/services/steady \
	'{"image":"nginx:1.27-alpine","domains":[{"host":"steady.localhost","port":80}]}' >/dev/null || fail "deploy steady"
moving nginx:1.27-alpine || fail "deploy moving"
retry 90 "steady never served" serves steady.localhost nginx
retry 90 "moving never served" serves moving.localhost nginx
retry 30 "moving's first deploy did not succeed" deployed
# Every route change reloads Caddy, which closes its old listening socket:
# the kernel must hand that socket's queued connections to the new one, or
# a reload resets them (internal/reconcile/proxy.go, migrateSysctl).
proxy_pid="$(docker inspect -f '{{.State.Pid}}' slipway-proxy)" || fail "no edge proxy container"
[ "$(nsenter -t "$proxy_pid" -n cat /proc/sys/net/ipv4/tcp_migrate_req)" = 1 ] ||
	fail "the edge proxy's network namespace does not migrate queued connections (net.ipv4.tcp_migrate_req)"
probe steady steady.localhost &
probe moving moving.localhost &
sleep 10
probes_ok "before any fault"

log "--- slipd is killed three times in the middle of a deploy"
moving httpd:2.4-alpine || fail "deploy httpd to moving"
for i in 1 2 3; do
	systemctl kill -s KILL slipd
	log "killed slipd ($i)"
	sleep 1
	retry 30 "slipd did not come back after kill $i" slipd_up
done
retry 90 "moving never served httpd after slipd was killed" serves moving.localhost "It works"
retry 60 "the deploy did not settle as succeeded after slipd was killed" deployed
retry 30 "the node did not reconnect after slipd was killed" node_connected
probes_ok "while slipd was killed"

log "--- slipd and the agent are cut off from each other for a minute"
# shellcheck disable=SC2086
iptables -I $cut_to
# shellcheck disable=SC2086
iptables -I $cut_from
moving nginx:1.27-alpine || fail "change moving while the agent is cut off"
sleep 60
serves moving.localhost "It works" || fail "moving changed while its agent was cut off from slipd"
probes_ok "while the agent was cut off"
# shellcheck disable=SC2086
iptables -D $cut_to
# shellcheck disable=SC2086
iptables -D $cut_from
log "the link is back"
retry 90 "the node did not reconnect after the link came back" node_connected
retry 90 "moving never got the change made while it was cut off" serves moving.localhost nginx
retry 60 "the deploy made while cut off did not succeed" deployed
probes_ok "after the link came back"

log "--- the disk fills up"
mkdir -p "$fill_dir"
# fill_to PERCENT NAME: add a file so the disk is that full; 100 takes every
# free block, root's reserve too, until writing fails.
fill_to() {
	# shellcheck disable=SC2046 # three numbers: blocks, free blocks, block size
	set -- "$1" "$2" $(stat -f -c '%b %f %S' /)
	total=$(($3 * $5)) free=$(($4 * $5))
	if [ "$1" = 100 ]; then
		add=$((free - 64 * 1024 * 1024))
	else
		add=$((total * $1 / 100 - (total - free)))
	fi
	[ "$add" -le 0 ] || fallocate -l "$add" "$fill_dir/$2" || fail "fill the disk to $1%"
	if [ "$1" = 100 ]; then
		dd if=/dev/zero of="$fill_dir/$2-rest" bs=1M 2>/dev/null || true
	fi
	log "the disk is $1% full: $(df -h --output=used,avail / | tail -n 1)"
}
disk_alert() { api GET '/api/v1/alerts?firing=1' | jq -e '[.alerts[] | select(.rule == "disk_full")] | length > 0'; }
fill_to 95 almost
retry 90 "no disk-full alert at 95%" disk_alert
probes_ok "with the disk 95% full"
fill_to 100 all
# A deploy now cannot start its container, or its change cannot be saved;
# either way what runs must keep serving.
moving httpd:2.4-alpine || log "slipd refused a change with the disk full"
sleep 60
probes_ok "with the disk full"
rm -rf "$fill_dir"
log "freed the disk: $(df -h --output=used,avail / | tail -n 1)"
retry 60 "slipd did not recover after the disk was freed" slipd_up
retry 60 "the API did not recover after the disk was freed" node_connected
api PUT /api/v1/projects/default/services/moving/env '{"env":{"CHAOS":"recovered"}}' >/dev/null ||
	fail "change moving after the disk was freed"
retry 90 "a deploy after the disk was freed did not succeed" deployed
no_disk_alert() { ! disk_alert; }
retry 90 "the disk-full alert did not clear" no_disk_alert
sleep 5
probes_ok "after the disk was freed"

log "--- one app takes all the memory, another never stops logging"
kept="$(cat /sys/fs/cgroup/slipway.slice/memory.max)" || fail "apps do not run in slipway.slice"
[ "$kept" != max ] && [ "$kept" -lt "$(awk '/^MemTotal/ { printf "%d", $2 * 1024 }' /proc/meminfo)" ] ||
	fail "slipway.slice may use all of the memory: $kept"
app() { docker ps -aq --filter "label=slipway.workload=default-$1" | head -n 1; }
[ "$(docker inspect -f '{{.HostConfig.PidsLimit}} {{.HostConfig.OomScoreAdj}} {{index .HostConfig.LogConfig.Config "max-size"}}' "$(app steady)")" = "4096 500 10m" ] ||
	fail "steady runs without its limits"
api PUT /api/v1/projects/default/services/chatty '{"image":"busybox:1.37","command":["yes","a line of output that nobody asked for"],"cpu_millis":500}' >/dev/null ||
	fail "deploy chatty"
retry 60 "chatty never ran" sh -c 'docker ps -q --filter label=slipway.workload=default-chatty | grep -q .'
before="$(systemctl show -p MainPID --value slipd) $(systemctl show -p MainPID --value slip-agent)"
# How often apps together reached the limit they share: then every app waits
# for memory, not only the one that wants more.
shared_limit() { awk '/^max / { print $2 }' /sys/fs/cgroup/slipway.slice/memory.events.local; }
reached="$(shared_limit)"
# Forty processes that each fill 1 GiB and keep it: more than the runner has,
# within seconds and without using its CPUs up.
# shellcheck disable=SC2016 # the container's shell expands it
hog='for i in $(seq 40); do dd if=/dev/zero bs=1G count=1 2>/dev/null | sleep 600 & done; wait'
api PUT /api/v1/projects/default/services/hog "{\"image\":\"busybox:1.37\",\"command\":[\"sh\",\"-c\",\"$hog\"]}" >/dev/null ||
	fail "deploy hog"
oom_kills() { [ "$(awk '/^oom_kill / { print $2 }' /sys/fs/cgroup/slipway.slice/memory.events)" -gt 0 ]; }
retry 60 "the hog was never killed" oom_kills
sleep 20
[ "$before" = "$(systemctl show -p MainPID --value slipd) $(systemctl show -p MainPID --value slip-agent)" ] ||
	fail "slipd or the agent was killed for an app's memory"
[ "$(shared_limit)" = "$reached" ] || fail "one app used up the memory all apps share: its own ceiling did not hold"
logs="$(docker inspect -f '{{.LogPath}}' "$(app chatty)")"
size="$(du -cm "$logs"* | tail -n 1 | cut -f 1)"
[ "$size" -le 40 ] || fail "chatty's log takes $size MB"
[ -e "$logs.1" ] || fail "chatty's log was never rotated, so the limit was not tested"
log "the hog was killed, and chatty's log takes $size MB"
for s in hog chatty; do api DELETE "/api/v1/projects/default/services/$s" >/dev/null || fail "remove $s"; done
probes_ok "while an app took all the memory"

touch "$shm/stop"
sleep 1
report
[ "$(count "$shm/steady.ok")" -gt 500 ] || fail "the steady probe answered too few times to count"
echo "PASS"

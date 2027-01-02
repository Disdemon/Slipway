#!/bin/sh
# DokForge installer for Ubuntu 22.04, 24.04 and 26.04 and Debian 12 and 13,
# amd64 and arm64. See docs/adr/0015-install.md. It installs only releases
# signed by this repository's release workflow (docs/adr/0055-signed-releases.md).
#
# Take it from a release, not from the main branch: a release's installer is
# signed with it, and was tested with the programs it installs.
#
# Control plane (the first server; it runs apps too):
#   curl -fsSL https://github.com/Disdemon/DokForge/releases/latest/download/install.sh | sudo sh -s -- --domain dok.example.com
#
# Another server, with the command `dok token create` prints:
#   curl -fsSL .../install.sh | sudo sh -s -- join --server dok.example.com:7443 --token sj1....
#
# Upgrade: from the dashboard, dok upgrade latest, or sudo dokd upgrade
# (docs/adr/0029-self-upgrade.md); or run the same command again, which has
# dokd do that. Settings and data are kept.
#
# Restore a control plane from its backup onto a new server (it asks for the
# S3 storage and the recovery key; docs/adr/0030-control-plane-backup.md):
#   curl -fsSL .../install.sh | sudo sh -s -- --domain dok.example.com --restore
#
# Look first, changing nothing: add --check to the command you would run.
# Take DokForge off a server again, keeping its data: --remove
set -eu

REPO="Disdemon/DokForge"
VERSION="latest"
MODE="control-plane"
DOMAIN=""
EMAIL=""
SERVER=""
TOKEN=""
BINARIES="" # a folder of binaries, instead of downloading
UNSIGNED="" # accept a BINARIES folder that has no signature
SIGNED=""   # set once the release's signature has been checked
RESTORE=""
ADDRESS="" # the addresses the edge proxy takes 80 and 443 on; empty is all
BESIDE=""  # dokploy or coolify, whose proxy has 80 and 443 here; none ends it
CHECK=""       # only look
REMOVE=""      # take DokForge off
DELETE_DATA="" # with REMOVE: its data too
YES=""         # do not ask

# Where releases come from. A mirror may serve them: the signature is checked
# all the same.
RELEASES="${DOKFORGE_RELEASES_URL:-https://github.com/$REPO/releases}"
# cosign checks the signature. It is downloaded for that and removed again, so
# it need not be installed; these are the SHA-256 sums of the release used.
# Keep the version in step with .github/workflows/release.yml.
COSIGN_VERSION="v3.1.6"
COSIGN_SHA256_AMD64="318a99ade4156a0c4113aa983b46c0a0830fa7896a096c63121ee47b610a94c6"
COSIGN_SHA256_ARM64="bbb2ebc765f483cf9fac42da8763dddc2b55b350ee12ea0c44a520a6d6d52334"

# The same as in internal/upgrade/postgres.go, which moves servers to it.
PG_IMAGE="postgres:17.11-trixie"
PG_CONTAINER="dokforge-postgres"
PG_PORT="5439"
ETC="/etc/dokforge"
DOKD_DATA="/var/lib/dokd"
AGENT_DATA="/var/lib/dok-agent"
SOCKET="$DOKD_DATA/run/dokd.sock"
BIN="/usr/local/bin"
UNITS="/etc/systemd/system"
# The network between apps and servers, as internal/mesh/plan.go has it: its
# range, unless dokd is given another, and WireGuard's port.
MESH_CIDR="10.240.0.0/12"
MESH_PORT="51820"
MESH_PORT_ASKED="" # given with --mesh-port
MESH_IFACE="dkf-mesh"
CERTS="/etc/docker/certs.d"

say() { printf '%s\n' "$*"; }
step() { printf '\n==> %s\n' "$*"; }
warn() { printf 'warning: %s\n' "$*" >&2; }
die() {
	printf '\ndokforge install: %s\n' "$*" >&2
	exit 1
}

usage() {
	cat <<'EOF'
Install DokForge on this server.

  install.sh [--domain NAME] [--email ADDRESS] [--version vX.Y.Z]
      Install the control plane (dokd), and join this server to it so it
      runs apps too. The dashboard is served at https://NAME; without
      --domain, at <this server's IP>.sslip.io.

  install.sh join --server HOST:7443 --token TOKEN [--version vX.Y.Z]
      Install dok-agent and join this server to a control plane.

  install.sh --restore [--domain NAME] [--version vX.Y.Z]
      Install the control plane from its backup, on a new server: it asks
      for the S3 storage the backups are in and the recovery key, and
      restores the newest. Use the old --domain to keep the address.

--address IP[,IP] serves apps and the dashboard on these addresses of this
server only, for when something else needs ports 80 and 443 on another one.

--beside dokploy, or --beside coolify, shares this server with it: its proxy
keeps ports 80 and 443 and hands DokForge its visitors. Move your apps over one
at a time, then let DokForge take the ports. Once the other is gone, end it
with --beside none.

--mesh-port is the UDP port of the network between your servers, if something
else here has 51820. Give the same one to every server that joins.

--check looks at this server and says what is in the way. It changes nothing.
Give it with the other arguments you would install with.

install.sh --remove [--delete-data] [--yes]
      Take DokForge off this server and leave the rest as it was. It lists
      what it removes and asks first; --yes does not ask. Data is kept: the
      volumes of apps and databases, and DokForge's own folders. --delete-data
      deletes those too, for good.

--binaries DIR installs from a folder instead of downloading. A release's
files are checked (give --version); a folder you built needs --unsigned.

Once installed, upgrade from the dashboard or with: sudo dokd upgrade
Running this again upgrades in the same way, and replaces what is broken.
--email is given to Let's Encrypt.
EOF
}

# ---- arguments ----

need_value() {
	[ $# -ge 2 ] && [ -n "$2" ] || die "$1 needs a value"
}

while [ $# -gt 0 ]; do
	case "$1" in
	join) MODE="join" ;;
	--domain) need_value "$@"; DOMAIN="$2"; shift ;;
	--email) need_value "$@"; EMAIL="$2"; shift ;;
	--server) need_value "$@"; SERVER="$2"; shift ;;
	--token) need_value "$@"; TOKEN="$2"; shift ;;
	--mesh-port) need_value "$@"; MESH_PORT="$2"; MESH_PORT_ASKED=1; shift ;;
	--address) need_value "$@"; ADDRESS="$(printf '%s' "$2" | tr -d ' ')"; shift ;;
	--beside) need_value "$@"; BESIDE="$2"; shift ;;
	--version) need_value "$@"; VERSION="$2"; shift ;;
	--binaries) need_value "$@"; BINARIES="$2"; shift ;;
	--unsigned) UNSIGNED=1 ;;
	--restore) RESTORE=1 ;;
	--check) CHECK=1 ;;
	--remove) REMOVE=1 ;;
	--delete-data) DELETE_DATA=1 ;;
	--yes) YES=1 ;;
	-h | --help) usage; exit 0 ;;
	*) usage >&2; die "unknown argument: $1" ;;
	esac
	shift
done

[ -z "$DELETE_DATA" ] || [ -n "$REMOVE" ] || die "--delete-data goes with --remove"
[ -z "$CHECK" ] || [ -z "$REMOVE" ] || die "--check and --remove do not go together; --remove lists what it will do before it does it"

# ---- checks ----

supported_os() { case "$1" in ubuntu:22.04 | ubuntu:24.04 | ubuntu:26.04 | debian:12 | debian:13) return 0 ;; *) return 1 ;; esac; }
# The systems every change to this installer is tried on.
tested_os() { case "$1" in ubuntu:22.04 | ubuntu:24.04) return 0 ;; *) return 1 ;; esac; }

# arch prints the name releases use for this server's processor.
arch() {
	case "$(uname -m)" in
	x86_64 | amd64) echo amd64 ;;
	aarch64 | arm64) echo arm64 ;;
	*) return 1 ;;
	esac
}

# check_arguments fails for arguments that make no sense on this server.
check_arguments() {
	case "$MESH_PORT" in
	"" | *[!0-9]* | ??????*) die "--mesh-port $MESH_PORT is not a port" ;;
	esac
	# An installed dokd keeps the one it has.
	if [ -r "$ETC/dokd.env" ]; then
		was="$(setting "$ETC/dokd.env" DOKD_MESH_PORT)"
		[ -n "$MESH_PORT_ASKED" ] || MESH_PORT="${was:-$MESH_PORT}"
	fi
	case "$DOMAIN" in
	*[!A-Za-z0-9.-]* | .* | *. ) die "--domain $DOMAIN is not a host name" ;;
	esac
	for a in $(printf '%s' "$ADDRESS" | tr , ' '); do
		ip -o addr show 2>/dev/null | awk '{ sub("/.*", "", $4); print $4 }' | grep -qxF -e "$a" ||
			die "--address $a is not an address of this server; ip -brief address lists them"
	done
	case "$BESIDE" in
	"" | none) ;;
	dokploy | coolify)
		[ -z "$ADDRESS" ] || die "--beside and --address do not go together: the other proxy keeps the ports of every address"
		;;
	*) die "--beside is dokploy or coolify, or none to end it, not $BESIDE" ;;
	esac
}

preflight() {
	[ "$(id -u)" = 0 ] || die "run this as root, for example with sudo"
	command -v systemctl >/dev/null 2>&1 || die "this server has no systemd"
	[ -r /etc/os-release ] || die "cannot tell which Linux this is (no /etc/os-release)"
	# In a subshell: os-release sets VERSION, which is also ours.
	OS_ID="$(os_release ID)"
	OS_CODENAME="$(os_release VERSION_CODENAME)"
	OS_NAME="$(os_release PRETTY_NAME)"
	if ! supported_os "$OS_ID:$(os_release VERSION_ID)"; then
		if [ -z "${DOKFORGE_ANY_OS:-}" ]; then
			die "DokForge supports Ubuntu 22.04, 24.04 and 26.04 and Debian 12 and 13; this is ${OS_NAME:-unknown}. Set DOKFORGE_ANY_OS=1 to try anyway."
		fi
		warn "${OS_NAME:-this Linux} is not supported; going on because DOKFORGE_ANY_OS is set"
	elif ! tested_os "$OS_ID:$(os_release VERSION_ID)"; then
		say "${OS_NAME:-this Linux} should work, but is not tested by us yet. Please tell us if something does not."
	fi
	ARCH="$(arch)" || die "DokForge runs on amd64 and arm64; this server is $(uname -m)"
	check_arguments
	if [ "$BESIDE" = none ]; then
		other="$(other_platform)"
		[ -z "$other" ] || die "$(title "$other")'s proxy still runs here. Let DokForge take over the ports first, on the server's page in the dashboard"
	fi
	known_release
	[ -z "$UNSIGNED" ] || [ -n "$BINARIES" ] || die "--unsigned goes with --binaries; a download is always checked"
	if [ -n "$BINARIES" ]; then
		if [ -f "$BINARIES/SHA256SUMS.sigstore.json" ]; then
			[ "$VERSION" != "latest" ] || die "$BINARIES is signed: say which release it is with --version vX.Y.Z"
		elif [ -z "$UNSIGNED" ]; then
			die "$BINARIES has no SHA256SUMS.sigstore.json, so nothing says who made these files; pass --unsigned if you built them yourself"
		fi
	fi
	if [ -n "$RESTORE" ]; then
		[ "$MODE" = "control-plane" ] || die "--restore is for the control plane, not join"
		[ ! -f "$ETC/dokd.env" ] || die "DokForge is already installed here; restore onto a new server"
	fi
	if [ "$MODE" = "join" ] && [ ! -f "$AGENT_DATA/node.json" ]; then
		[ -n "$SERVER" ] && [ -n "$TOKEN" ] || die "join needs --server and --token; run dok token create to get them"
	fi
}

# os_release prints one field of /etc/os-release.
os_release() {
	# shellcheck disable=SC1091
	(. /etc/os-release && eval "printf '%s' \"\${$1:-}\"")
}

APT_UPDATED=""
apt_install() {
	if [ -z "$APT_UPDATED" ]; then
		apt_get update -q
		APT_UPDATED=1
	fi
	apt_get install -y -q "$@"
}

# apt_get runs apt-get, and waits up to ten minutes while something else has
# it: a new server installs its own updates when it first starts.
apt_get() {
	tries=0
	until out="$(LC_ALL=C DEBIAN_FRONTEND=noninteractive apt-get "$@" 2>&1)"; do
		case "$out" in
		*"Could not get lock"* | *"Unable to lock"* | *"Unable to acquire the dpkg"*) ;;
		*)
			printf '%s\n' "$out" >&2
			die "apt-get $1 did not work; it says why above"
			;;
		esac
		[ "$tries" -gt 0 ] || say "Waiting for this server to finish installing its own updates."
		tries=$((tries + 1))
		[ "$tries" -lt 120 ] || die "something else on this server has been installing software for ten minutes. Wait until it is done, and run this again"
		sleep 5
	done
}

# port_taken PORT [ADDRESSES] [u for UDP]: what listens on the port where we
# would, as "program on address"; nothing if it is free. Without ADDRESSES we
# take it on all of them, so any listener is in the way.
port_taken() {
	ss "-Hl${3:-t}np" "sport = :$1" 2>/dev/null | while read -r _ _ _ at _ who; do
		at="${at%:*}"
		at="${at%%%*}"
		at="${at#[}"
		at="${at%]}"
		case ",$2," in
		,, | *",$at,"*) ;;
		*) case "$at" in 0.0.0.0 | :: | "*") ;; *) continue ;; esac ;;
		esac
		who="$(printf '%s' "$who" | sed -n 's/^users:(("\([^"]*\)".*/\1/p')"
		if [ "$who" = docker-proxy ]; then
			name="$(docker ps --filter "publish=$1" --format '{{.Names}}' 2>/dev/null | head -n 1)"
			[ -z "$name" ] || who="the container $name"
		fi
		case "$at" in 0.0.0.0 | :: | "*") at="every address" ;; esac
		echo "${who:-another program}, on $at"
	done | head -n 1
}

# other_platform prints dokploy or coolify if its proxy runs here.
other_platform() {
	command -v docker >/dev/null 2>&1 || return 0
	docker ps --format '{{.Names}}' 2>/dev/null | while read -r name; do
		case "$name" in
		dokploy-traefik | dokploy-traefik.*) echo dokploy ;;
		coolify-proxy) echo coolify ;;
		esac
	done | head -n 1
}

# title is how a platform writes its name.
title() { case "$1" in dokploy) echo Dokploy ;; *) echo Coolify ;; esac; }

# known_release fails for a release from when DokForge was called Slipway: its
# programs and folders have other names.
known_release() {
	[ -z "$BINARIES" ] || [ "$VERSION" != "latest" ] || return 0
	command -v curl >/dev/null 2>&1 || apt_install curl ca-certificates
	resolve_latest
	case "$VERSION" in
	v0.[0-5].*) die "$VERSION is from before DokForge, when it was called Slipway, and this installer cannot install it. Nothing was changed." ;;
	esac
}

# beside_runs fails if the platform of --beside has no proxy here that can
# hand DokForge its visitors.
beside_runs() {
	here="$(other_platform)"
	[ -z "$here" ] || [ "$here" = "$BESIDE" ] || die "this server has $(title "$here"), not $(title "$BESIDE"). Nothing was changed.
Run this again with: --beside $here"
	[ -n "$here" ] || die "$(title "$BESIDE")'s proxy does not run on this server. Nothing was changed.
Start it and run this again, or leave out --beside if $(title "$BESIDE") is gone."
	if [ "$BESIDE" = coolify ]; then
		case "$(docker container inspect --format '{{.Config.Image}}' coolify-proxy 2>/dev/null)" in
		*traefik*) ;;
		*) die "Coolify's proxy here is not Traefik, and DokForge can only share a server with that one. Nothing was changed.
Switch it to Traefik in Coolify, under the server's Proxy, and run this again." ;;
		esac
	fi
	say "$(title "$BESIDE") keeps ports 80 and 443, and DokForge runs beside it."
}

# ports_free fails if ports 80 or 443 are in use where the edge proxy would
# take them. Beside another platform, its proxy has them.
ports_free() {
	case "$BESIDE" in dokploy | coolify) beside_runs; return 0 ;; esac
	command -v ss >/dev/null 2>&1 || return 0
	other="$(other_platform)"
	for p in 80 443; do
		taken="$(port_taken "$p" "$ADDRESS")"
		[ -z "$taken" ] || [ -z "$other" ] || [ -n "$ADDRESS" ] || die "port $p is in use by $taken. $(title "$other") runs here. Nothing was changed.
DokForge can run beside it, so that you can move your apps over one at a time.
Run this again and add: --beside $other"
		[ -z "$taken" ] || die "port $p is in use by $taken. DokForge serves your apps on ports 80 and 443. Nothing was changed.
Stop that program and run this again, use another server, or, if this one has
an address with both ports free, add: --address THAT_IP"
	done
}

# agent_port_free fails if dokd's port for servers is in use.
agent_port_free() {
	command -v ss >/dev/null 2>&1 || return 0
	taken="$(port_taken 7443 "")"
	[ -z "$taken" ] || die "port 7443 is in use by $taken. DokForge's servers connect to it. Nothing was changed.
Stop that program and run this again."
}

# ---- what is in the way ----

# found LEVEL MESSAGE: one finding, ok, warning or problem. With --check each
# is a line. While installing, a problem stops it before anything is changed,
# a warning is only said, and ok is silent. MESSAGE ends without a full stop.
PROBLEMS=0
WARNINGS=0
found() {
	if [ -n "$CHECK" ]; then
		printf '%-8s %s\n' "$1" "$2"
		case "$1" in
		problem) PROBLEMS=$((PROBLEMS + 1)) ;;
		warning) WARNINGS=$((WARNINGS + 1)) ;;
		esac
		return 0
	fi
	case "$1" in
	problem) die "$2. Nothing was changed." ;;
	warning) warn "$2" ;;
	esac
}

# soft is a problem for --check and only a warning while installing: the
# install works, but a part of DokForge will not.
soft() { if [ -n "$CHECK" ]; then found problem "$1"; else found warning "$1"; fi; }

docker_answers() { command -v docker >/dev/null 2>&1 && docker info >/dev/null 2>&1; }

check_docker() {
	if ! command -v docker >/dev/null 2>&1; then
		found ok "Docker is not installed; the installer installs it"
		return 0
	fi
	case "$(command -v docker)" in
	/snap/*) found problem "Docker here is the snap package, which cannot share DokForge's folders with containers. DokForge needs Docker from docker.com or from your Linux" ;;
	esac
	if ! docker info >/dev/null 2>&1; then
		# The installer starts a Docker that is only stopped.
		[ -z "$CHECK" ] || found problem "Docker is installed but does not answer; see: journalctl -u docker"
		return 0
	fi
	case "$(docker info --format '{{.SecurityOptions}}' 2>/dev/null || true)" in
	*rootless*) found problem "Docker runs rootless; DokForge needs Docker running as root" ;;
	esac
	# A Docker too old to say uses iptables.
	case "$(docker info --format '{{.FirewallBackend.Driver}}' 2>/dev/null || true)" in
	nftables*) found problem "Docker uses its nftables firewall; DokForge needs the default, iptables" ;;
	*) found ok "Docker $(docker version --format '{{.Server.Version}}' 2>/dev/null || true) answers" ;;
	esac
}

check_wireguard() {
	virt="$(systemd-detect-virt -c 2>/dev/null || true)"
	case "$virt" in none) virt="" ;; esac
	# modprobe -n only says whether the module could be loaded.
	if [ -d /sys/module/wireguard ] ||
		{ [ -z "$virt" ] && command -v modprobe >/dev/null 2>&1 && modprobe -n -q wireguard 2>/dev/null; }; then
		found ok "the kernel has WireGuard"
	elif [ -n "$virt" ]; then
		found warning "this server is a $virt container, with the kernel of its host, and whether that has WireGuard cannot be told from here. Without it, apps on different servers do not reach each other"
	else
		soft "the kernel has no WireGuard, which the network between apps and servers needs"
	fi
}

check_mesh_port() {
	command -v ss >/dev/null 2>&1 || return 0
	taken="$(port_taken "$MESH_PORT" "" u)"
	if [ -z "$taken" ]; then
		found ok "port $MESH_PORT/udp is free"
	elif ip link show dev "$MESH_IFACE" >/dev/null 2>&1; then
		found ok "port $MESH_PORT/udp is DokForge's"
	else
		found problem "port $MESH_PORT/udp is in use by $taken, perhaps another WireGuard. DokForge's servers reach each other on it. Give DokForge another one: --mesh-port 51830"
	fi
}

# overlapping RANGE: prints the first line of stdin, "range where", whose range
# shares addresses with RANGE.
overlapping() {
	awk -v want="$1" '
		function num(s, p) { split(s, p, /[.\/]/); return p[1] * 16777216 + p[2] * 65536 + p[3] * 256 + p[4] }
		function bits(s, p) { return split(s, p, "/") > 1 ? p[2] + 0 : 32 }
		$1 ~ /^[0-9]+\.[0-9]+\.[0-9]+\.[0-9]+(\/[0-9]+)?$/ {
			m = bits($1); if (bits(want) < m) m = bits(want)
			d = 2 ^ (32 - m)
			if (int(num($1) / d) == int(num(want) / d)) { print; exit }
		}'
}

# networks prints the ranges this server is on, but for DokForge's own.
networks() {
	ip -4 -o route show 2>/dev/null | awk '
		$1 == "default" || / dev dkf/ { next }
		$1 == "blackhole" || $1 == "unreachable" || $1 == "prohibit" { print $2 " a route"; next }
		{ print $1 " a route" }'
	docker_answers || return 0
	own="$(docker network ls -q --filter label=dokforge.mesh 2>/dev/null || true)"
	for n in $(docker network ls -q 2>/dev/null); do
		case "$own" in *"$n"*) continue ;; esac
		name="$(docker network inspect --format '{{.Name}}' "$n" 2>/dev/null || true)"
		for r in $(docker network inspect --format '{{range .IPAM.Config}}{{.Subnet}} {{end}}' "$n" 2>/dev/null); do
			printf '%s the Docker network %s\n' "$r" "$name"
		done
	done
}

check_addresses() {
	command -v ip >/dev/null 2>&1 || return 0
	range=""
	[ ! -r "$ETC/dokd.env" ] || range="$(setting "$ETC/dokd.env" DOKD_MESH_CIDR)"
	range="${range:-$MESH_CIDR}"
	hit="$(networks | overlapping "$range")"
	if [ -z "$hit" ]; then
		found ok "the addresses DokForge uses between apps, $range, are not used here"
	else
		soft "the addresses DokForge uses between apps, $range, overlap ${hit#* } (${hit%% *}). Give dokd another range (DOKD_MESH_CIDR in $ETC/dokd.env) before a second server joins"
	fi
}

# An old database volume without its settings would get a new password, which
# does not open it.
check_old_database() {
	[ "$MODE" = control-plane ] && [ ! -f "$ETC/dokd.env" ] || return 0
	docker_answers || return 0
	docker volume inspect "$PG_CONTAINER" >/dev/null 2>&1 || return 0
	found problem "the volume $PG_CONTAINER of an earlier DokForge is here, but not its settings ($ETC/dokd.env), so it cannot be opened. Put the settings back, or delete that data with: install.sh --remove --delete-data"
}

# The problems an install must not begin with.
install_gate() {
	check_docker
	check_mesh_port
	check_wireguard
	check_addresses
	check_old_database
}

check_system() {
	if [ "$(id -u)" = 0 ]; then found ok "running as root"; else found problem "not root; run this with sudo"; fi
	name="an unknown system"
	id=""
	if [ -r /etc/os-release ]; then
		name="$(os_release PRETTY_NAME)"
		id="$(os_release ID):$(os_release VERSION_ID)"
	fi
	if supported_os "$id"; then
		found ok "$name is supported"
	else
		found problem "$name is not supported: DokForge supports Ubuntu 22.04, 24.04 and 26.04 and Debian 12 and 13"
	fi
	if arch >/dev/null; then found ok "the processor is $(arch)"; else found problem "the processor is $(uname -m); DokForge runs on amd64 and arm64"; fi
	if command -v systemctl >/dev/null 2>&1; then found ok "systemd is here"; else found problem "this server has no systemd"; fi
}

check_platform() {
	here="$(other_platform)"
	case "$BESIDE" in
	dokploy | coolify)
		if [ -z "$here" ]; then
			found problem "$(title "$BESIDE")'s proxy does not run here, so --beside does not fit"
			return 0
		fi
		if [ "$here" != "$BESIDE" ]; then
			found problem "this server has $(title "$here"), not $(title "$BESIDE"); use --beside $here"
			return 0
		fi
		proxy="$(docker ps --format '{{.Names}}' 2>/dev/null | grep -E '^(dokploy-traefik(\..*)?|coolify-proxy)$' | head -n 1)"
		case "$(docker container inspect --format '{{.Config.Image}}' "$proxy" 2>/dev/null || true)" in
		*traefik*) found ok "$(title "$here") runs here, and its proxy is Traefik" ;;
		*) found problem "$(title "$here")'s proxy is not Traefik, which DokForge needs to run beside it" ;;
		esac
		case "$here" in dokploy) dir="/etc/dokploy/traefik/dynamic" ;; *) dir="/data/coolify/proxy/dynamic" ;; esac
		if [ -d "$dir" ]; then
			found ok "its proxy's folder $dir is there"
		else
			found problem "its proxy's folder $dir is not there, so DokForge cannot hand it your domains"
		fi
		;;
	*)
		if [ -z "$here" ]; then
			found ok "no Dokploy or Coolify proxy runs here"
		elif [ -n "$ADDRESS" ]; then
			found ok "$(title "$here") runs here; DokForge takes another address"
		else
			found problem "$(title "$here") runs here; add --beside $here"
		fi
		;;
	esac
}

check_ports() {
	if ! command -v ss >/dev/null 2>&1; then
		found warning "ss is not installed, so the ports cannot be looked at"
		return 0
	fi
	for p in 80 443; do
		taken="$(port_taken "$p" "$ADDRESS")"
		case "$taken:$BESIDE" in
		:*) found ok "port $p is free" ;;
		*dokforge-proxy*) found ok "port $p is DokForge's" ;;
		*:dokploy | *:coolify) found ok "port $p stays with $taken" ;;
		*) found problem "port $p is in use by $taken" ;;
		esac
	done
	if [ "$MODE" = control-plane ]; then
		taken="$(port_taken 7443 "")"
		case "$taken" in
		"") found ok "port 7443 is free" ;;
		dokd,*) found ok "port 7443 is DokForge's" ;;
		*) found problem "port 7443 is in use by $taken. DokForge's servers connect to it" ;;
		esac
	fi
	check_mesh_port
}

# meminfo NAME: a line of /proc/meminfo, in MB.
meminfo() { awk -v n="$1:" '$1 == n { printf "%d", $2 / 1024 }' /proc/meminfo 2>/dev/null; }

check_memory() {
	total="$(meminfo MemTotal)"
	free="$(meminfo MemAvailable)"
	swap="$(meminfo SwapTotal)"
	[ -n "$total" ] && [ -n "$free" ] || return 0
	# No minimum is documented. DokForge keeps at least 256 MiB back for the
	# system (ADR 0057) and brings a database and services of its own, so under
	# 1 GiB available there is little room next to what runs already.
	if [ "$free" -lt 1024 ]; then
		found warning "only $free MB of $total MB memory is free (swap: ${swap:-0} MB)"
	elif [ "${swap:-0}" = 0 ] && [ "$total" -lt 4096 ]; then
		found warning "$free MB of $total MB memory is free, and there is no swap for when that runs out"
	else
		found ok "$free MB of $total MB memory is free (swap: ${swap:-0} MB)"
	fi
}

# free_in DIR: the GB free on its disk; nothing if it is not there.
free_in() { df -Pk "$1" 2>/dev/null | awk 'NR == 2 { printf "%d", $4 / 1048576 }'; }

check_disk() {
	dir=""
	used=""
	if docker_answers; then
		dir="$(docker info --format '{{.DockerRootDir}}' 2>/dev/null || true)"
		used="$(docker system df --format '{{.Type}} {{.Size}}' 2>/dev/null | awk '{ printf "%s%s", (NR > 1 ? ", " : ""), $0 }')"
	fi
	[ -d "$dir" ] || dir=/var/lib
	free="$(free_in "$dir")"
	# Docker 29 keeps images here, which may be another disk.
	images="$(free_in /var/lib/containerd)"
	if [ -n "$images" ] && [ "$images" -lt "${free:-0}" ]; then
		dir=/var/lib/containerd
		free="$images"
	fi
	[ -n "$free" ] || return 0
	used="${used:+; Docker uses now: $used}"
	# Looking for holes in images alone needs about 7 GB for a while (the guide
	# on image scanning), besides the images themselves.
	if [ "$free" -lt 10 ]; then
		found warning "only $free GB is free for Docker in $dir$used"
	else
		found ok "$free GB is free for Docker in $dir$used"
	fi
}

check_leftovers() {
	if { [ -f "$ETC/dokd.env" ] && [ -f "$UNITS/dokd.service" ]; } ||
		{ [ -f "$AGENT_DATA/node.json" ] && [ -f "$UNITS/dok-agent.service" ]; }; then
		found ok "DokForge is installed here; the installer upgrades it"
	elif [ -f "$ETC/dokd.env" ] || [ -f "$AGENT_DATA/node.json" ]; then
		found warning "settings and data of an earlier DokForge are here ($ETC, $AGENT_DATA); the installer uses them again"
	elif { docker_answers && [ -n "$(docker ps -aq --filter label=dokforge.managed)" ]; } ||
		ip link show dev "$MESH_IFACE" >/dev/null 2>&1; then
		found warning "parts of an earlier DokForge are here; --remove takes them off"
	else
		found ok "no earlier DokForge is here"
	fi
	check_old_database
}

check_firewall() {
	if command -v ufw >/dev/null 2>&1 && ufw status 2>/dev/null | grep -q "Status: active"; then
		found ok "ufw is on; the installer opens DokForge's ports in it"
	elif [ "$(iptables -S INPUT 2>/dev/null | head -n 1)" = "-P INPUT DROP" ]; then
		found warning "this server's firewall drops what comes in; let in 80/tcp, 443/tcp, 443/udp, 7443/tcp and $MESH_PORT/udp"
	else
		found ok "no firewall on this server is seen in the way"
	fi
	found ok "a firewall at your hosting company cannot be seen from here: it must let in 80/tcp, 443/tcp, 443/udp, and for more servers 7443/tcp and $MESH_PORT/udp"
}

check_domain() {
	[ -n "$DOMAIN" ] || return 0
	at="$(getent ahostsv4 "$DOMAIN" 2>/dev/null | awk '{ print $1 }' | sort -u)"
	if [ -z "$at" ]; then
		found warning "$DOMAIN has no address yet; point it at this server"
		return 0
	fi
	mine="$(public_ip)
$(ip -4 -o addr show 2>/dev/null | awk '{ sub("/.*", "", $4); print $4 }')"
	for a in $at; do
		if printf '%s\n' "$mine" | grep -qxF -e "$a"; then
			found ok "$DOMAIN points at this server"
			return 0
		fi
	done
	found warning "$DOMAIN points at $(printf '%s' "$at" | tr '\n' ' '), not at an address of this server"
}

reaches() { curl -sSI -o /dev/null --max-time 15 "$1" >/dev/null 2>&1; }

check_internet() {
	if ! command -v curl >/dev/null 2>&1; then
		found warning "curl is not installed, so GitHub and Docker Hub cannot be tried"
		return 0
	fi
	if reaches https://github.com/; then
		found ok "GitHub can be reached"
	elif [ -n "$BINARIES" ]; then
		found warning "GitHub cannot be reached"
	else
		found problem "GitHub cannot be reached, and releases come from there"
	fi
	if reaches https://registry-1.docker.io/v2/; then
		found ok "Docker Hub can be reached"
	else
		found warning "Docker Hub cannot be reached, and DokForge's images come from there unless Docker uses a mirror"
	fi
	[ -z "$BINARIES" ] || [ "$VERSION" != latest ] || return 0
	v="$VERSION"
	if [ "$v" = latest ]; then
		v="$(curl -fsSL -o /dev/null -w '%{url_effective}' "$RELEASES/latest" 2>/dev/null || true)"
		v="${v##*/}"
	fi
	case "$v" in
	v0.[0-5].*) found problem "$v is from before DokForge, when it was called Slipway, and this installer cannot install it" ;;
	esac
}

run_check() {
	check_arguments
	# An installed DokForge keeps what it was told.
	if [ -z "$BESIDE" ] && [ -r "$ETC/dok-agent.env" ]; then
		BESIDE="$(setting "$ETC/dok-agent.env" DOK_AGENT_BESIDE)"
		# Deleted from DokForge, it is not missed.
		! grep -q '"gone":true' "$AGENT_DATA/beside.json" 2>/dev/null || BESIDE=""
	fi
	say "Looking at this server. Nothing is changed."
	check_system
	check_docker
	check_platform
	check_ports
	check_wireguard
	check_memory
	check_disk
	check_addresses
	check_leftovers
	check_firewall
	check_domain
	check_internet
	say ""
	say "Problems: $PROBLEMS. Warnings: $WARNINGS."
	[ "$PROBLEMS" = 0 ]
}

# ---- removing ----

LEFT="" # what could not be removed
left() {
	warn "could not remove: $*"
	LEFT="$LEFT
  $*"
}

has_unit() { [ -f "$UNITS/$1.service" ] || systemctl is-active --quiet "$1" 2>/dev/null; }

# DokForge's containers: those with a label only it sets, and its database's.
our_containers() {
	docker_answers || return 0
	{
		for l in dokforge.managed dokforge.node dokforge.pre-deploy dokforge.cron dokforge.keeps; do
			docker ps -a --filter "label=$l" --format '{{.Names}}'
		done
		docker ps -a --format '{{.Names}}' | grep -xF -e "$PG_CONTAINER" -e "$PG_CONTAINER-previous" -e dokforge-upgrade || true
	} | sort -u
}

our_networks() {
	docker_answers || return 0
	docker network ls --filter label=dokforge.managed --format '{{.Name}}'
}

# DokForge's volumes, and no other platform's: those with its label, those with
# exactly the names it gives its own, and those its apps' containers have
# mounted, which $ETC/volumes remembers after the containers are gone. A name
# that only starts with dokforge- proves nothing.
our_volumes() {
	docker_answers || return 0
	{
		docker volume ls -q --filter label=dokforge.managed
		for c in $(docker ps -aq --filter label=dokforge.workload); do
			docker container inspect --format '{{range .Mounts}}{{if eq .Type "volume"}}{{.Name}}{{println}}{{end}}{{end}}' "$c" |
				grep '^dokforge-' || true
		done
		noted="$(cat "$ETC/volumes" 2>/dev/null || true)"
		for v in "$PG_CONTAINER" dokforge-proxy-data dokforge-registry dokforge-buildkit $noted; do
			if docker volume inspect "$v" >/dev/null 2>&1; then echo "$v"; fi
		done
	} | sed '/^$/d' | sort -u
}

# Volumes with a name like DokForge's that nothing shows are its.
strangers() {
	docker_answers || return 0
	mine="$(our_volumes)"
	named="$(docker volume ls -q | grep '^dokforge-' || true)"
	for v in $named; do
		printf '%s\n' "$mine" | grep -qxF -e "$v" || echo "$v"
	done
}

our_binaries() {
	for f in "$BIN/dokd" "$BIN/dok-agent" "$BIN/dok" "$BIN/dokd.previous" "$BIN/dokd.undo" "$BIN/dok-agent.previous"; do
		# Go writes the module's name into the program.
		if [ -f "$f" ] && grep -q 'github.com/Disdemon/DokForge' "$f" 2>/dev/null; then echo "$f"; fi
	done
}

# The one file DokForge writes in the other platform's proxy folder.
our_files() {
	for f in /etc/dokploy/traefik/dynamic/dokforge.yml /data/coolify/proxy/dynamic/dokforge.yml; do
		if [ -f "$f" ] && grep -q 'Written by DokForge' "$f"; then echo "$f"; fi
	done
}

# The registry certificates DokForge marked as its own.
our_certs() {
	for d in "$CERTS"/*; do
		if [ -f "$d/.dokforge" ]; then echo "$d"; fi
	done
}

# DokForge's firewall chains, as table:chain-it-hangs-from:its-name; see
# internal/mesh/firewall.go.
CHAINS="filter:DOCKER-USER:DOKFORGE-FWD filter:INPUT:DOKFORGE-IN nat:POSTROUTING:DOKFORGE-NAT mangle:FORWARD:DOKFORGE-MSS"

our_chains() {
	command -v iptables >/dev/null 2>&1 || return 0
	for c in $CHAINS; do
		if iptables -w -t "${c%%:*}" -S "${c##*:}" >/dev/null 2>&1; then echo "$c"; fi
	done
}

# Whether DokForge has the ports of another platform that is still here. The
# agent notes that in beside.json.
must_give_back() {
	state="$AGENT_DATA/beside.json"
	[ -f "$state" ] && ! grep -q '"gone":true' "$state" && grep -qE '"(ports|changing)":true' "$state"
}

remove_containers() { # NAME...
	for c in "$@"; do
		# Nameless volumes of DokForge's own parts go with them; an app's stay.
		v=""
		for l in dokforge.proxy dokforge.tunnel dokforge.registry dokforge.buildkit; do
			[ -z "$(docker ps -aq --filter "name=^/$c\$" --filter "label=$l")" ] || v="-v"
		done
		# shellcheck disable=SC2086 # nothing, or one argument
		docker rm -f $v "$c" >/dev/null || left "the container $c"
	done
}

# give_back hands ports 80 and 443 back before anything else goes, so that the
# other platform's visitors are not cut off. The agent does it: it knows how the
# other proxy ran, and turns the platform on again if it is off.
give_back() {
	step "Giving ports 80 and 443 back to the other platform"
	"$BIN/dok-agent" ports back --data-dir "$AGENT_DATA" ||
		die "the other platform did not get its ports back, so nothing was removed. To remove DokForge all the same, run this with DOKFORGE_REMOVE_ANYWAY=1"
}

remove_chains() {
	for c in $CHAINS; do
		table="${c%%:*}"
		target="${c##*:}"
		from="${c#*:}"
		from="${from%:*}"
		while iptables -w -t "$table" -C "$from" -j "$target" >/dev/null 2>&1; do
			iptables -w -t "$table" -D "$from" -j "$target" || break
		done
		iptables -w -t "$table" -S "$target" >/dev/null 2>&1 || continue
		{ iptables -w -t "$table" -F "$target" && iptables -w -t "$table" -X "$target"; } || left "the firewall chain $target in the table $table"
	done
}

# Only rules the installer noted that it added, and only for ports nothing
# else listens on.
remove_ufw() {
	command -v ufw >/dev/null 2>&1 || return 0
	[ -f "$ETC/ufw-added" ] || return 0
	# shellcheck disable=SC2013 # A rule is one word.
	for rule in $(sort -u "$ETC/ufw-added"); do
		proto=""
		[ "${rule#*/}" != udp ] || proto=u
		taken="$(port_taken "${rule%/*}" "" "$proto")"
		if [ -n "$taken" ]; then
			say "ufw still allows $rule, which is used by $taken. To close it: ufw delete allow $rule"
		else
			ufw delete allow "$rule" >/dev/null || left "the ufw rule: ufw delete allow $rule"
		fi
	done
	rm -f /etc/dokforge/ufw-added
}

list() { # TITLE ITEMS
	[ -n "$2" ] || return 0
	say "$1"
	for item in $2; do
		say "  $item"
	done
}

our_folders() {
	for d in "$ETC" "$DOKD_DATA" "$AGENT_DATA"; do
		[ ! -d "$d" ] || echo "$d"
	done
}

kept_summary() {
	kept="$(our_volumes)"
	folders="$(our_folders)"
	list "Kept volumes (docker volume ls):" "$kept"
	list "Kept folders ($ETC/master.key opens the secrets in the database):" "$folders"
	if [ -f "$ETC/dokd.env" ]; then
		say "To have DokForge back with its projects and data, run the installer again as the first time."
	elif [ -f "$AGENT_DATA/node.json" ]; then
		say "To join this server again, run: install.sh join"
	fi
	[ -z "$kept$folders" ] || say "To delete all of that for good: install.sh --remove --delete-data"
}

# delete_data deletes what DokForge kept: its volumes, the images it built and
# its folders.
delete_data() {
	if command -v docker >/dev/null 2>&1 && ! docker_answers; then
		left "no data was deleted: Docker does not answer"
		return 0
	fi
	step "Deleting DokForge's data"
	failed=""
	for v in $(our_volumes); do
		docker volume rm "$v" >/dev/null || {
			left "the volume $v"
			failed=1
		}
	done
	if docker_answers; then
		for i in $(docker images --filter 'reference=dokforge.local/*' --format '{{.Repository}}:{{.Tag}}'); do
			docker rmi "$i" >/dev/null || left "the image $i"
		done
	fi
	if [ -n "$failed" ]; then
		left "DokForge's folders, kept to tell its volumes apart when this runs again"
		return 0
	fi
	# Written out, so that no empty variable can widen it.
	rm -rf /etc/dokforge /var/lib/dokd /var/lib/dok-agent || left "DokForge's folders"
}

run_remove() {
	[ "$(id -u)" = 0 ] || die "run this as root, for example with sudo"
	command -v systemctl >/dev/null 2>&1 || die "this server has no systemd"
	units=""
	for u in dokd dok-agent; do
		! has_unit "$u" || units="$units $u"
	done
	containers="$(our_containers)"
	networks="$(our_networks)"
	files="$(our_files)"
	certs="$(our_certs)"
	chains="$(our_chains)"
	binaries="$(our_binaries)"
	iface=""
	! ip link show dev "$MESH_IFACE" >/dev/null 2>&1 || iface="$MESH_IFACE"
	rules=""
	[ ! -f "$ETC/ufw-added" ] || rules="$(sort -u "$ETC/ufw-added")"
	volumes=""
	folders=""
	if [ -n "$DELETE_DATA" ]; then
		volumes="$(our_volumes)"
		folders="$(our_folders)"
	fi
	if command -v docker >/dev/null 2>&1 && ! docker_answers; then
		left "what is in Docker, which does not answer; start it and run this again"
	fi
	back=""
	[ -n "${DOKFORGE_REMOVE_ANYWAY:-}" ] || ! must_give_back || back=1

	if [ -z "$units$containers$networks$files$certs$chains$binaries$iface$rules$volumes$folders" ]; then
		[ -z "$LEFT" ] || die "Docker does not answer; nothing else of DokForge is here"
		say "Nothing of DokForge is left to remove."
		kept_summary
		return 0
	fi

	say "This takes DokForge off this server. It removes:"
	[ -z "$back" ] || say "First the other platform gets ports 80 and 443 back, and runs as it did before."
	list "Files in the other platform's proxy folder:" "$files"
	list "Services:" "$units"
	list "Containers, which stops the apps and databases DokForge runs here:" "$containers"
	list "Docker networks:" "$networks"
	list "Network interface:" "$iface"
	list "Firewall chains:" "$chains"
	list "Registry certificates of Docker:" "$certs"
	list "Programs:" "$binaries"
	list "ufw rules DokForge added, if nothing else uses the port:" "$rules"
	if [ -n "$DELETE_DATA" ]; then
		list "AND DELETES FOR GOOD these volumes:" "$volumes"
		list "AND these folders, with the key to the secrets and the backups kept here:" "$folders"
	else
		say "Data is kept."
	fi
	list "Left alone, though the name looks like DokForge's:" "$(strangers)"
	say "Domains that only DokForge serves stop answering. Docker itself and downloaded images stay."
	[ ! -f "$ETC/dokd.env" ] || say "Other servers that joined keep their apps running, without a control plane."
	if [ -z "$YES" ]; then
		if ! (: </dev/tty) 2>/dev/null; then
			say "Nothing was changed. To do this, run it again with --yes."
			exit 1
		fi
		printf 'Type yes to go on: ' >/dev/tty
		answer=""
		read -r answer </dev/tty || true
		[ "$answer" = yes ] || die "not confirmed. Nothing was changed."
	fi

	# An upgrade under way would start a service again.
	systemctl stop dok-agent-upgrade-guard.timer dok-agent-upgrade-guard.service dok-agent-upgrade-boot.service dokd-upgrade.service >/dev/null 2>&1 || true
	systemctl disable dok-agent-upgrade-boot.service dokd-upgrade.service >/dev/null 2>&1 || true
	[ -z "$back" ] || give_back
	# The agent first: it would put back what goes.
	case "$units" in
	*dok-agent*)
		step "Stopping dok-agent"
		if ! systemctl disable --now dok-agent >/dev/null 2>&1 && systemctl is-active --quiet dok-agent; then
			die "dok-agent does not stop, and would put back what is removed. Nothing was removed"
		fi
		;;
	esac
	# Looked for again: the agent writes it when the ports go back.
	files="$(our_files)"
	for f in $files; do
		rm -f "${f:?}" || left "$f"
	done
	# The other proxy reads its folder again before DokForge's goes.
	[ -z "$files" ] || sleep 3
	case "$units" in
	*dokd*)
		systemctl disable --now dokd >/dev/null 2>&1 || ! systemctl is-active --quiet dokd || left "the service dokd, which does not stop"
		;;
	esac

	containers="$(our_containers)"
	if [ -n "$containers" ]; then
		step "Removing containers"
		# Remembered, so that --delete-data can still tell them apart later.
		volumes="$(our_volumes)"
		if [ -n "$volumes" ]; then
			(umask 077 && mkdir -p "$ETC" && printf '%s\n' "$volumes" >"$ETC/volumes")
		fi
		# Stopped first, so that databases end cleanly.
		for c in $containers; do
			docker stop -t 30 "$c" >/dev/null || true
		done
		# shellcheck disable=SC2086 # names have no spaces
		remove_containers $containers
	fi
	for n in $(our_networks); do
		docker network rm "$n" >/dev/null || left "the Docker network $n (is another container on it?)"
	done
	systemctl stop dokforge.slice >/dev/null 2>&1 || true
	systemctl revert dokforge.slice >/dev/null 2>&1 || true
	! command -v iptables >/dev/null 2>&1 || remove_chains
	if [ -n "$iface" ]; then
		ip link del "$MESH_IFACE" || left "the network interface $MESH_IFACE"
	fi
	# Only the files the agent writes there; a folder with more in it stays.
	for d in $certs; do
		rm -f "${d:?}/ca.crt" "${d:?}/client.cert" "${d:?}/client.key" "${d:?}/.dokforge"
		rmdir "$d" || left "$d"
	done
	remove_ufw
	rm -f /etc/systemd/system/dokd.service /etc/systemd/system/multi-user.target.wants/dokd.service \
		/etc/systemd/system/dok-agent.service /etc/systemd/system/multi-user.target.wants/dok-agent.service \
		/etc/systemd/system/dokd-upgrade.service /etc/systemd/system/dok-agent-upgrade-boot.service ||
		left "the service files"
	systemctl daemon-reload || true
	systemctl reset-failed dokd dok-agent >/dev/null 2>&1 || true
	for f in $binaries; do
		rm -f "${f:?}" || left "$f"
	done
	[ -z "$DELETE_DATA" ] || delete_data

	step "Done"
	[ -n "$DELETE_DATA" ] || kept_summary
	if [ -n "$LEFT" ]; then
		say "Not everything could be removed:$LEFT"
		exit 1
	fi
	say "DokForge is off this server."
}

# ---- Docker ----

install_docker() {
	if command -v docker >/dev/null 2>&1 && docker info >/dev/null 2>&1; then
		say "Docker $(docker version --format '{{.Server.Version}}' 2>/dev/null || echo '') is already installed."
		return
	fi
	step "Installing Docker"
	apt_install ca-certificates curl
	install -m 0755 -d /etc/apt/keyrings
	curl -fsSL "https://download.docker.com/linux/$OS_ID/gpg" -o /etc/apt/keyrings/docker.asc
	chmod a+r /etc/apt/keyrings/docker.asc
	printf 'deb [arch=%s signed-by=/etc/apt/keyrings/docker.asc] https://download.docker.com/linux/%s %s stable\n' \
		"$(dpkg --print-architecture)" "$OS_ID" "$OS_CODENAME" >/etc/apt/sources.list.d/docker.list
	APT_UPDATED=""
	apt_install docker-ce docker-ce-cli containerd.io
	systemctl enable --now docker >/dev/null 2>&1
	docker info >/dev/null 2>&1 || die "Docker was installed but does not answer; see: journalctl -u docker"
}

# ---- DokForge's binaries ----

TMP=""
cleanup() { [ -z "$TMP" ] || rm -rf "$TMP"; }
trap cleanup EXIT

# resolve_latest turns "latest" into the release's name, which its signature
# must be for.
resolve_latest() {
	if [ "$VERSION" = "latest" ]; then
		url="$(curl -fsSL -o /dev/null -w '%{url_effective}' "$RELEASES/latest")" ||
			die "could not look up the latest release at $RELEASES/latest. Has DokForge been released?"
		case "$url" in
		*/tag/v*) VERSION="${url##*/tag/}" ;;
		*) die "there is no release at $RELEASES/latest. Has DokForge been released?" ;;
		esac
	fi
	case "$VERSION" in
	v[0-9]*) ;;
	*) die "$VERSION is not a release, such as v1.2.3" ;;
	esac
	case "$VERSION" in
	*[!A-Za-z0-9.+-]*) die "$VERSION is not a release, such as v1.2.3" ;;
	esac
}

# verify_sums checks that $TMP/SHA256SUMS was signed, as $TMP's copy of
# SHA256SUMS.sigstore.json says, by the release workflow of $REPO on the tag
# $VERSION: that it is this repository's and this release's.
verify_sums() {
	case "$ARCH" in
	amd64) sum="$COSIGN_SHA256_AMD64" ;;
	*) sum="$COSIGN_SHA256_ARM64" ;;
	esac
	step "Checking the release's signature"
	curl -fsSL -o "$TMP/cosign" "https://github.com/sigstore/cosign/releases/download/$COSIGN_VERSION/cosign-linux-$ARCH" ||
		die "could not download cosign $COSIGN_VERSION, which checks the release's signature"
	printf '%s  %s\n' "$sum" "$TMP/cosign" | sha256sum -c --quiet - >/dev/null 2>&1 ||
		die "the downloaded cosign does not match its checksum; not installing anything"
	chmod 0755 "$TMP/cosign"
	"$TMP/cosign" version >/dev/null 2>&1 ||
		die "cosign does not run from $TMP. If /var/tmp is mounted noexec, run the installer with TMPDIR set to a folder that allows it"
	TUF_ROOT="$TMP/sigstore" "$TMP/cosign" verify-blob \
		--bundle "$TMP/SHA256SUMS.sigstore.json" \
		--certificate-identity "https://github.com/$REPO/.github/workflows/release.yml@refs/tags/$VERSION" \
		--certificate-oidc-issuer "https://token.actions.githubusercontent.com" \
		"$TMP/SHA256SUMS" >"$TMP/cosign.log" 2>&1 || {
		cat "$TMP/cosign.log" >&2
		die "the signature of release $VERSION does not check out: these files were not made by $REPO's release workflow for $VERSION, or Sigstore (tuf-repo-cdn.sigstore.dev) cannot be reached. Nothing was installed"
	}
	rm -f "$TMP/cosign"
	SIGNED=1
	say "Signed by $REPO's release workflow for $VERSION."
}

# get NAME puts one file of the release in $TMP, from the folder or the
# download, and checks it against SHA256SUMS when that was verified.
get() {
	if [ -n "$BINARIES" ]; then
		cp "$BINARIES/$1" "$TMP/$1" || return 1
	else
		curl -fsSL -o "$TMP/$1" "$base/$1" || {
			warn "could not download $base/$1"
			return 1
		}
	fi
	[ -z "$SIGNED" ] ||
		(cd "$TMP" && grep "  $1\$" SHA256SUMS | sha256sum -c --quiet - >/dev/null 2>&1) || {
		warn "$1 does not match the release's checksum"
		return 1
	}
}

# room stops before a full disk does.
room() {
	for d in "$BIN" /var/lib; do
		free="$(df -Pk "$d" 2>/dev/null | awk 'NR == 2 { printf "%d", $4 / 1024 }')"
		[ -z "$free" ] || [ "$free" -ge 1024 ] ||
			die "only $free MB is free on the disk that has $d, and installing needs 1024. Nothing was changed. Make room, for example with: docker image prune -a"
	done
}

# fetch puts the named programs in $TMP. A release's SHA256SUMS has its
# signature checked first, then each program is checked against it. A folder
# without a signature was accepted with --unsigned, and is taken as it is.
fetch() {
	command -v curl >/dev/null 2>&1 || apt_install curl ca-certificates
	room
	# Not /tmp, which newer systems keep in memory.
	TMP="$(mktemp -d "${TMPDIR:-/var/tmp}/dokforge.XXXXXX")"
	if [ -n "$BINARIES" ]; then
		step "Getting $* from $BINARIES"
		if [ -f "$BINARIES/SHA256SUMS.sigstore.json" ]; then
			cp "$BINARIES/SHA256SUMS" "$BINARIES/SHA256SUMS.sigstore.json" "$TMP/"
			resolve_latest
			verify_sums
		fi
	else
		resolve_latest
		base="$RELEASES/download/$VERSION"
		step "Downloading $* ($VERSION, linux/$ARCH)"
		curl -fsSL -o "$TMP/SHA256SUMS" "$base/SHA256SUMS" ||
			die "could not download $base/SHA256SUMS. Has DokForge $VERSION been released?"
		curl -fsSL -o "$TMP/SHA256SUMS.sigstore.json" "$base/SHA256SUMS.sigstore.json" ||
			die "release $VERSION has no signature ($base/SHA256SUMS.sigstore.json); not installing it"
		verify_sums
	fi
	for name in "$@"; do
		get "$name-linux-$ARCH" || die "could not get $name-linux-$ARCH; not installing it"
		chmod 0755 "$TMP/$name-linux-$ARCH"
	done
}

# put installs what fetch got. Each is written next to the old one and then
# takes its place in one step, so there is never half a program.
put() {
	for name in "$@"; do
		install -m 0755 "$TMP/$name-linux-$ARCH" "$BIN/$name.new" || {
			rm -f "$BIN/$name.new"
			die "could not write $BIN/$name.new. The $name that was there still is"
		}
	done
	for name in "$@"; do
		mv -f "$BIN/$name.new" "$BIN/$name" || die "could not replace $BIN/$name"
	done
	say "Installed $(version_of "$BIN/$1")."
}

# version_of prints what a program says it is: dokd v1.2.3 (commit ...).
version_of() { "$1" -version 2>/dev/null || "$1" version 2>/dev/null || echo "$1"; }
second() { awk 'NR == 1 { print $2 }'; }

# older A B: whether release A came before B. Builds that are no release are
# older than nothing.
older() {
	case "$1:$2" in
	v[0-9]*:v[0-9]*) ;;
	*) return 1 ;;
	esac
	[ "$1" != "$2" ] || return 1
	# sort puts a ~ before the end of a line: v1.0.0-rc.1 comes before v1.0.0.
	a="$(printf '%s' "$1" | tr - '~')"
	b="$(printf '%s' "$2" | tr - '~')"
	[ "$(printf '%s\n%s\n' "$a" "$b" | sort -V | head -n 1)" = "$a" ]
}

# running_dokd prints the version of the dokd that runs here.
running_dokd() {
	systemctl is-active --quiet dokd || return 0
	curl -fsS -m 10 http://127.0.0.1:7070/api/v1/version 2>/dev/null | sed -n 's/^{"version": *"\([^"]*\)".*/\1/p'
}

# hand_over has the dokd that runs upgrade itself and then the servers: it
# saves its database first, and comes back if the new one does not work. It
# fails if that is not needed, or dokd does not run to do it.
hand_over() {
	was="$(running_dokd)"
	new="$(version_of "$TMP/dokd-linux-$ARCH" | second)"
	[ -n "$was" ] && [ "$was" != "$new" ] || return 1
	step "Upgrading dokd $was to $new"
	# dokd gives the other servers their agents from there.
	for a in amd64 arm64; do
		[ -n "$SIGNED" ] || [ -f "$BINARIES/dok-agent-linux-$a" ] || continue
		get "dok-agent-linux-$a" || die "could not get dok-agent-linux-$a. Nothing was upgraded"
	done
	if [ -n "$SIGNED" ]; then
		set -- --binaries "$TMP" --version "$VERSION"
	else
		(cd "$TMP" && sha256sum -- dok*-linux-* >SHA256SUMS) || die "could not write to $TMP. Nothing was upgraded"
		set -- --binaries "$TMP" --unsigned
	fi
	if "$BIN/dokd" upgrade "$@"; then
		# One that is too old to upgrade itself was left as it is.
		[ "$(version_of "$BIN/dok-agent" | second)" = "$new" ] || put dok-agent
		return 0
	fi
	[ "$(running_dokd)" = "$new" ] || die "dokd was not upgraded to $new; it says why above. To see where it is: sudo dokd upgrade status"
	warn "dokd runs $new now, but not every server could follow. It says above why"
}

# keep_release leaves a verified release's agents where dokd looks for them,
# with SHA256SUMS and its signature, so dokd can give them to the servers
# without reaching GitHub or Sigstore. Without them it downloads them then.
keep_release() {
	[ -n "$SIGNED" ] || return 0
	for a in amd64 arm64; do
		get "dok-agent-linux-$a" || {
			warn "dokd will download the agents when a server needs one"
			return 0
		}
	done
	dir="$DOKD_DATA/releases/$VERSION"
	(
		umask 077
		mkdir -p "$dir"
		cp "$TMP/SHA256SUMS" "$TMP/SHA256SUMS.sigstore.json" "$TMP/dok-agent-linux-amd64" "$TMP/dok-agent-linux-arm64" "$dir/"
		chmod 0755 "$dir/dok-agent-linux-amd64" "$dir/dok-agent-linux-arm64"
	)
}

# ---- settings ----

secret() { od -An -N24 -tx1 /dev/urandom | tr -d ' \n'; }

public_ip() {
	ip -4 route get 1.1.1.1 2>/dev/null | sed -n 's/.* src \([0-9.]*\).*/\1/p' | head -n 1
}

pick_domain() {
	[ -z "$DOMAIN" ] || return 0
	if [ -n "$ADDRESS" ]; then
		addr="$(printf '%s\n' "$ADDRESS" | tr , '\n' | grep -v : | head -n 1)"
	else
		addr="$(public_ip)"
	fi
	case "$addr" in
	"" | 10.* | 192.168.* | 127.* | 169.254.* | 172.1[6-9].* | 172.2[0-9].* | 172.3[01].* | 100.6[4-9].* | 100.[7-9][0-9].* | 100.1[01][0-9].* | 100.12[0-7].*)
		die "this server's address is ${addr:-unknown}, which is not public, so <ip>.sslip.io cannot reach it. Point a DNS name at this server and pass --domain NAME"
		;;
	esac
	DOMAIN="$(printf '%s' "$addr" | tr . -).sslip.io"
	say "No --domain given: the dashboard will be at https://$DOMAIN"
}

write_settings() {
	umask 077
	mkdir -p "$ETC"
	pg_password="$(secret)"
	cat >"$ETC/postgres.env" <<EOF
POSTGRES_USER=dokforge
POSTGRES_DB=dokforge
POSTGRES_PASSWORD=$pg_password
EOF
	cat >"$ETC/dokd.env" <<EOF
# dokd's settings (dokd -help lists them). After a change: systemctl restart dokd
DOKD_DATABASE_URL=postgres://dokforge:$pg_password@127.0.0.1:$PG_PORT/dokforge?sslmode=disable
DOKD_DATA_DIR=$DOKD_DATA
DOKD_ADDR=127.0.0.1:7070
DOKD_SOCKET=$SOCKET
DOKD_AGENT_ADDR=:7443
DOKD_ADVERTISE=$DOMAIN,localhost,127.0.0.1
DOKD_PUBLIC_URL=https://$DOMAIN
DOKD_ACME_EMAIL=$EMAIL
DOKD_MASTER_KEY_FILE=$ETC/master.key
DOKD_MESH_PORT=$MESH_PORT
EOF
	cat >"$ETC/dok-agent.env" <<EOF
# dok-agent's settings on the control plane's server. After a change: systemctl restart dok-agent
DOK_AGENT_DASHBOARD_DOMAIN=$DOMAIN
DOK_AGENT_DASHBOARD_SOCKET=$SOCKET
EOF
	umask 022
}

# setting reads one value from an env file.
setting() { sed -n "s/^$2=//p" "$1" | tail -n 1; }

# keep_address saves --address in the agent's settings; without it, they stay
# as they are.
keep_address() {
	[ -n "$ADDRESS" ] || return 0
	mkdir -p "$ETC"
	touch "$ETC/dok-agent.env"
	sed -i '/^DOK_AGENT_EDGE_ADDRESS=/d' "$ETC/dok-agent.env"
	printf 'DOK_AGENT_EDGE_ADDRESS=%s\n' "$ADDRESS" >>"$ETC/dok-agent.env"
}

# keep_beside saves --beside in the agent's settings; without it, they stay as
# they are.
keep_beside() {
	[ -n "$BESIDE" ] || return 0
	mkdir -p "$ETC"
	touch "$ETC/dok-agent.env"
	sed -i '/^DOK_AGENT_BESIDE=/d' "$ETC/dok-agent.env"
	[ "$BESIDE" = none ] || printf 'DOK_AGENT_BESIDE=%s\n' "$BESIDE" >>"$ETC/dok-agent.env"
}

# ---- services ----

start_postgres() {
	if docker container inspect "$PG_CONTAINER" >/dev/null 2>&1; then
		docker start "$PG_CONTAINER" >/dev/null
	else
		step "Starting Postgres for dokd"
		docker run -d --name "$PG_CONTAINER" --restart unless-stopped \
			--log-driver json-file --log-opt max-size=10m --log-opt max-file=3 --oom-score-adj -500 \
			--env-file "$ETC/postgres.env" \
			-v dokforge-postgres:/var/lib/postgresql/data \
			-p "127.0.0.1:$PG_PORT:5432" \
			"$PG_IMAGE" >/dev/null
	fi
	i=0
	# Over TCP: during its first start Postgres listens only on its socket.
	until docker exec "$PG_CONTAINER" pg_isready -q -h 127.0.0.1 -U dokforge -d dokforge >/dev/null 2>&1; do
		i=$((i + 1))
		[ "$i" -lt 90 ] || die "Postgres did not start; see: docker logs $PG_CONTAINER"
		sleep 1
	done
}

write_units() {
	if [ "$MODE" = "control-plane" ]; then
		cat >"$UNITS/dokd.service" <<EOF
[Unit]
Description=DokForge control plane (dokd)
Documentation=https://github.com/$REPO
After=network-online.target docker.service
Wants=network-online.target docker.service

[Service]
EnvironmentFile=$ETC/dokd.env
ExecStart=$BIN/dokd
Restart=always
RestartSec=3
OOMScoreAdjust=-500
LimitNOFILE=65536

[Install]
WantedBy=multi-user.target
EOF
	fi
	cat >"$UNITS/dok-agent.service" <<EOF
[Unit]
Description=DokForge node agent (dok-agent)
Documentation=https://github.com/$REPO
After=network-online.target docker.service
Wants=network-online.target docker.service

[Service]
EnvironmentFile=-$ETC/dok-agent.env
ExecStart=$BIN/dok-agent run --data-dir $AGENT_DATA
Restart=always
RestartSec=3
OOMScoreAdjust=-500

[Install]
WantedBy=multi-user.target
EOF
	systemctl daemon-reload
}

# start enables a service and starts it, or restarts it to run new binaries.
start() {
	systemctl enable "$1" >/dev/null 2>&1
	systemctl restart "$1"
}

wait_dokd() {
	i=0
	until curl -fsS -o /dev/null http://127.0.0.1:7070/healthz 2>/dev/null; do
		i=$((i + 1))
		[ "$i" -lt 60 ] || die "dokd did not start; see: journalctl -u dokd"
		sleep 1
	done
}

join_local() {
	[ ! -f "$AGENT_DATA/node.json" ] || return 0
	step "Joining this server to the control plane"
	# shellcheck disable=SC1091
	token="$(set -a && . "$ETC/dokd.env" && set +a && "$BIN/dokd" admin join-token)" ||
		die "could not make a join token; see: journalctl -u dokd"
	"$BIN/dok-agent" join --server 127.0.0.1:7443 --token "$token" --data-dir "$AGENT_DATA" >/dev/null
}

open_firewall() {
	command -v ufw >/dev/null 2>&1 || return 0
	ufw status 2>/dev/null | grep -q "Status: active" || return 0
	for rule in "$@"; do
		added="$(ufw allow "$rule")"
		# Noted, so that --remove closes only what was opened here.
		case "$added" in
		*Skipping*) ;;
		*"Rule added"*) (mkdir -p "$ETC" && printf '%s\n' "$rule" >>"$ETC/ufw-added") ;;
		esac
	done
	say "Opened $* in ufw."
}

# wait_dashboard waits for the edge proxy to serve the dashboard over HTTPS,
# which includes getting its certificate.
wait_dashboard() {
	insecure=""
	case "$DOMAIN" in *.localhost) insecure="-k" ;; esac
	at="$(setting "$ETC/dok-agent.env" DOK_AGENT_EDGE_ADDRESS)"
	at="${at%%,*}"
	case "$at" in "") at="127.0.0.1" ;; *:*) at="[$at]" ;; esac
	i=0
	# shellcheck disable=SC2086
	until curl -fsS $insecure -o /dev/null --resolve "$DOMAIN:443:$at" "https://$DOMAIN/healthz" 2>/dev/null; do
		i=$((i + 1))
		if [ "$i" -ge 120 ]; then
			if [ -n "$(setting "$ETC/dok-agent.env" DOK_AGENT_BESIDE)" ]; then
				warn "https://$DOMAIN does not answer yet. Check that its DNS points at this server: the other platform's proxy gets its certificate. Then see: journalctl -u dok-agent"
				return 0
			fi
			warn "https://$DOMAIN does not answer yet. Check that its DNS points at this server and ports 80 and 443 are open, then see: journalctl -u dok-agent"
			return 0
		fi
		sleep 1
	done
}

# ---- the two installs ----

install_control_plane() {
	upgrade=""
	[ ! -f "$ETC/dokd.env" ] || upgrade=1
	# Also after --remove, which keeps the settings: the ports may be taken now.
	if [ -z "$upgrade" ] || [ ! -f "$UNITS/dokd.service" ]; then
		ports_free
		agent_port_free
		install_gate
	fi
	install_docker
	fetch dokd dok-agent dok
	if [ -n "$upgrade" ] && [ -x "$BIN/dokd" ]; then
		new="$(version_of "$TMP/dokd-linux-$ARCH" | second)"
		was="$(version_of "$BIN/dokd" | second)"
		! older "$new" "$was" || die "$new is older than the dokd here, $was, and could not read its database. Nothing was changed. To go back to the version before the last upgrade: sudo dokd upgrade undo"
	fi
	if [ -z "$upgrade" ]; then
		pick_domain
		write_settings
	else
		DOMAIN="$(setting "$ETC/dok-agent.env" DOK_AGENT_DASHBOARD_DOMAIN)"
		say "Upgrading; keeping the settings in $ETC."
		# Installs from before secrets were sealed: dokd makes the key here.
		[ -z "$MESH_PORT_ASKED" ] || printf 'DOKD_MESH_PORT=%s\n' "$MESH_PORT" >>"$ETC/dokd.env"
		[ -n "$(setting "$ETC/dokd.env" DOKD_MASTER_KEY_FILE)" ] ||
			printf 'DOKD_MASTER_KEY_FILE=%s\n' "$ETC/master.key" >>"$ETC/dokd.env"
	fi
	keep_address
	keep_beside
	start_postgres
	if [ -n "$upgrade" ] && hand_over; then
		put dok
	else
		put dokd dok-agent dok
	fi
	write_units
	if [ -n "$RESTORE" ]; then
		step "Restoring the control plane from its backup"
		# shellcheck disable=SC1091
		(set -a && . "$ETC/dokd.env" && set +a && "$BIN/dokd" restore) ||
			die "the restore did not finish. Fix what it says, run: sudo dokd restore, then run this installer again without --restore"
	fi
	step "Starting dokd"
	start dokd
	wait_dokd
	keep_release
	join_local
	start dok-agent
	open_firewall 80/tcp 443/tcp 443/udp 7443/tcp "$MESH_PORT/udp"
	step "Waiting for https://$DOMAIN (the first certificate can take a minute)"
	wait_dashboard

	step "DokForge is running"
	say "Dashboard:  https://$DOMAIN"
	case "$BESIDE" in
	dokploy | coolify) say "Move apps:  open Move in there, and choose $(title "$BESIDE") on this server." ;;
	esac
	if [ -s "$DOKD_DATA/setup-code" ]; then
		say "Setup code: $(cat "$DOKD_DATA/setup-code")"
		say ""
		say "Open the dashboard and enter the setup code to make the owner account."
	fi
	if [ -s "$DOKD_DATA/restore-notes.txt" ]; then
		cat "$DOKD_DATA/restore-notes.txt"
		rm -f "$DOKD_DATA/restore-notes.txt"
	else
		say "Turn on Settings → Backups → Backup of DokForge itself: if this server is lost, install.sh --restore rebuilds it from the backup."
		say "Until then, keep a copy of $ETC/master.key: the secrets in the database cannot be read without it."
	fi
	say "From your computer:  dok --server https://$DOMAIN login"
	say "Add a server:        dok token create, then run what it prints there."
}

install_node() {
	if [ ! -f "$AGENT_DATA/node.json" ] || [ ! -f "$UNITS/dok-agent.service" ]; then
		ports_free
		install_gate
	fi
	install_docker
	fetch dok-agent
	put dok-agent
	keep_address
	keep_beside
	write_units
	# One that was removed from DokForge joins anew; any other goes on as it is.
	# Older releases do not know how.
	again=""
	! "$BIN/dok-agent" join -h 2>&1 | grep -q take-over || again=--take-over
	if [ -n "$again" ] || [ ! -f "$AGENT_DATA/node.json" ]; then
		step "Joining $SERVER"
		# shellcheck disable=SC2086 # empty is no argument
		"$BIN/dok-agent" join $again --server "$SERVER" --token "$TOKEN" --data-dir "$AGENT_DATA"
	else
		say "Already joined; upgrading dok-agent."
	fi
	start dok-agent
	open_firewall 80/tcp 443/tcp 443/udp "$MESH_PORT/udp"
	step "This server is part of the cluster"
	say "It shows on the dashboard's Servers page, or with: dok nodes"
}

if [ -n "$REMOVE" ]; then
	run_remove
	exit 0
fi
if [ -n "$CHECK" ]; then
	if run_check; then exit 0; else exit 1; fi
fi
preflight
if [ "$MODE" = "join" ]; then
	install_node
else
	install_control_plane
fi

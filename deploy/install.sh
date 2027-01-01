#!/bin/sh
# Slipway installer for Ubuntu 22.04/24.04 and Debian 12, amd64 and arm64.
# See docs/adr/0015-install.md. It installs only releases signed by this
# repository's release workflow (docs/adr/0055-signed-releases.md).
#
# Control plane (the first server; it runs apps too):
#   curl -fsSL https://raw.githubusercontent.com/Disdemon/Slipway/main/deploy/install.sh | sudo sh -s -- --domain slip.example.com
#
# Another server, with the command `slip token create` prints:
#   curl -fsSL .../install.sh | sudo sh -s -- join --server slip.example.com:7443 --token sj1....
#
# Upgrade: from the dashboard, slip upgrade latest, or sudo slipd upgrade
# (docs/adr/0029-self-upgrade.md); or run the same command again. Settings
# and data are kept.
#
# Restore a control plane from its backup onto a new server (it asks for the
# S3 storage and the recovery key; docs/adr/0030-control-plane-backup.md):
#   curl -fsSL .../install.sh | sudo sh -s -- --domain slip.example.com --restore
set -eu

REPO="Disdemon/Slipway"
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

# Where releases come from. A mirror may serve them: the signature is checked
# all the same.
RELEASES="${SLIPWAY_RELEASES_URL:-https://github.com/$REPO/releases}"
# cosign checks the signature. It is downloaded for that and removed again, so
# it need not be installed; these are the SHA-256 sums of the release used.
# Keep the version in step with .github/workflows/release.yml.
COSIGN_VERSION="v3.1.6"
COSIGN_SHA256_AMD64="318a99ade4156a0c4113aa983b46c0a0830fa7896a096c63121ee47b610a94c6"
COSIGN_SHA256_ARM64="bbb2ebc765f483cf9fac42da8763dddc2b55b350ee12ea0c44a520a6d6d52334"

PG_IMAGE="postgres:17"
PG_CONTAINER="slipway-postgres"
PG_PORT="5439"
ETC="/etc/slipway"
SLIPD_DATA="/var/lib/slipd"
AGENT_DATA="/var/lib/slip-agent"
SOCKET="$SLIPD_DATA/run/slipd.sock"
BIN="/usr/local/bin"
UNITS="/etc/systemd/system"

say() { printf '%s\n' "$*"; }
step() { printf '\n==> %s\n' "$*"; }
warn() { printf 'warning: %s\n' "$*" >&2; }
die() {
	printf '\nslipway install: %s\n' "$*" >&2
	exit 1
}

usage() {
	cat <<'EOF'
Install Slipway on this server.

  install.sh [--domain NAME] [--email ADDRESS] [--version vX.Y.Z]
      Install the control plane (slipd), and join this server to it so it
      runs apps too. The dashboard is served at https://NAME; without
      --domain, at <this server's IP>.sslip.io.

  install.sh join --server HOST:7443 --token TOKEN [--version vX.Y.Z]
      Install slip-agent and join this server to a control plane.

  install.sh --restore [--domain NAME] [--version vX.Y.Z]
      Install the control plane from its backup, on a new server: it asks
      for the S3 storage the backups are in and the recovery key, and
      restores the newest. Use the old --domain to keep the address.

--address IP[,IP] serves apps and the dashboard on these addresses of this
server only, for when something else needs ports 80 and 443 on another one.

--beside dokploy, or --beside coolify, shares this server with it: its proxy
keeps ports 80 and 443 and hands Slipway its visitors. Move your apps over one
at a time, then let Slipway take the ports. Once the other is gone, end it
with --beside none.

--binaries DIR installs from a folder instead of downloading. A release's
files are checked (give --version); a folder you built needs --unsigned.

Once installed, upgrade from the dashboard or with: sudo slipd upgrade
Running this again upgrades too, without the automatic rollback.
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
	--address) need_value "$@"; ADDRESS="$(printf '%s' "$2" | tr -d ' ')"; shift ;;
	--beside) need_value "$@"; BESIDE="$2"; shift ;;
	--version) need_value "$@"; VERSION="$2"; shift ;;
	--binaries) need_value "$@"; BINARIES="$2"; shift ;;
	--unsigned) UNSIGNED=1 ;;
	--restore) RESTORE=1 ;;
	-h | --help) usage; exit 0 ;;
	*) usage >&2; die "unknown argument: $1" ;;
	esac
	shift
done

# ---- checks ----

preflight() {
	[ "$(id -u)" = 0 ] || die "run this as root, for example with sudo"
	command -v systemctl >/dev/null 2>&1 || die "this server has no systemd"
	[ -r /etc/os-release ] || die "cannot tell which Linux this is (no /etc/os-release)"
	# In a subshell: os-release sets VERSION, which is also ours.
	OS_ID="$(os_release ID)"
	OS_CODENAME="$(os_release VERSION_CODENAME)"
	OS_NAME="$(os_release PRETTY_NAME)"
	case "$OS_ID:$(os_release VERSION_ID)" in
	ubuntu:22.04 | ubuntu:24.04 | debian:12) ;;
	*)
		if [ -z "${SLIPWAY_ANY_OS:-}" ]; then
			die "Slipway supports Ubuntu 22.04 and 24.04 and Debian 12; this is ${OS_NAME:-unknown}. Set SLIPWAY_ANY_OS=1 to try anyway."
		fi
		warn "${OS_NAME:-this Linux} is not supported; going on because SLIPWAY_ANY_OS is set"
		;;
	esac
	case "$(uname -m)" in
	x86_64 | amd64) ARCH="amd64" ;;
	aarch64 | arm64) ARCH="arm64" ;;
	*) die "Slipway runs on amd64 and arm64; this server is $(uname -m)" ;;
	esac
	case "$DOMAIN" in
	*[!A-Za-z0-9.-]* | .* | *. ) die "--domain $DOMAIN is not a host name" ;;
	esac
	for a in $(printf '%s' "$ADDRESS" | tr , ' '); do
		ip -o addr show 2>/dev/null | awk '{ sub("/.*", "", $4); print $4 }' | grep -qxF -e "$a" ||
			die "--address $a is not an address of this server; ip -brief address lists them"
	done
	case "$BESIDE" in
	"") ;;
	none)
		other="$(other_platform)"
		[ -z "$other" ] || die "$(title "$other")'s proxy still runs here. Let Slipway take over the ports first, on the server's page in the dashboard"
		;;
	dokploy | coolify)
		[ -z "$ADDRESS" ] || die "--beside and --address do not go together: the other proxy keeps the ports of every address"
		;;
	*) die "--beside is dokploy or coolify, or none to end it, not $BESIDE" ;;
	esac
	beside_release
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
		[ ! -f "$ETC/slipd.env" ] || die "Slipway is already installed here; restore onto a new server"
	fi
	if [ "$MODE" = "join" ] && [ ! -f "$AGENT_DATA/node.json" ]; then
		[ -n "$SERVER" ] && [ -n "$TOKEN" ] || die "join needs --server and --token; run slip token create to get them"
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
		DEBIAN_FRONTEND=noninteractive apt-get update -q >/dev/null
		APT_UPDATED=1
	fi
	DEBIAN_FRONTEND=noninteractive apt-get install -y -q "$@" >/dev/null
}

# port_taken PORT [ADDRESSES]: what listens on the port where we would, as
# "program on address"; nothing if it is free. Without ADDRESSES we take it on
# all of them, so any listener is in the way.
port_taken() {
	ss -Hltnp "sport = :$1" 2>/dev/null | while read -r _ _ _ at _ who; do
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

# beside_release fails for a release from before --beside: it would not know the
# setting and go for ports 80 and 443, which the other proxy has.
beside_release() {
	case "$BESIDE" in dokploy | coolify) ;; *) return 0 ;; esac
	[ -z "$BINARIES" ] || [ "$VERSION" != "latest" ] || return 0
	command -v curl >/dev/null 2>&1 || apt_install curl ca-certificates
	resolve_latest
	case "$VERSION" in
	v0.[0-4].*) die "Slipway $VERSION cannot run beside $(title "$BESIDE") yet; that came with v0.5.0. Nothing was changed." ;;
	esac
}

# beside_runs fails if the platform of --beside has no proxy here that can
# hand Slipway its visitors.
beside_runs() {
	here="$(other_platform)"
	[ -z "$here" ] || [ "$here" = "$BESIDE" ] || die "this server has $(title "$here"), not $(title "$BESIDE"). Nothing was changed.
Run this again with: --beside $here"
	[ -n "$here" ] || die "$(title "$BESIDE")'s proxy does not run on this server. Nothing was changed.
Start it and run this again, or leave out --beside if $(title "$BESIDE") is gone."
	if [ "$BESIDE" = coolify ]; then
		case "$(docker inspect --format '{{.Config.Image}}' coolify-proxy 2>/dev/null)" in
		*traefik*) ;;
		*) die "Coolify's proxy here is not Traefik, and Slipway can only share a server with that one. Nothing was changed.
Switch it to Traefik in Coolify, under the server's Proxy, and run this again." ;;
		esac
	fi
	say "$(title "$BESIDE") keeps ports 80 and 443, and Slipway runs beside it."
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
Slipway can run beside it, so that you can move your apps over one at a time.
Run this again and add: --beside $other"
		[ -z "$taken" ] || die "port $p is in use by $taken. Slipway serves your apps on ports 80 and 443. Nothing was changed.
Stop that program and run this again, use another server, or, if this one has
an address with both ports free, add: --address THAT_IP"
	done
}

# agent_port_free fails if slipd's port for servers is in use.
agent_port_free() {
	command -v ss >/dev/null 2>&1 || return 0
	taken="$(port_taken 7443 "")"
	[ -z "$taken" ] || die "port 7443 is in use by $taken. Slipway's servers connect to it. Nothing was changed.
Stop that program and run this again."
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

# ---- Slipway's binaries ----

TMP=""
cleanup() { [ -z "$TMP" ] || rm -rf "$TMP"; }
trap cleanup EXIT

# resolve_latest turns "latest" into the release's name, which its signature
# must be for.
resolve_latest() {
	if [ "$VERSION" = "latest" ]; then
		url="$(curl -fsSL -o /dev/null -w '%{url_effective}' "$RELEASES/latest")" ||
			die "could not look up the latest release at $RELEASES/latest. Has Slipway been released?"
		case "$url" in
		*/tag/v*) VERSION="${url##*/tag/}" ;;
		*) die "there is no release at $RELEASES/latest. Has Slipway been released?" ;;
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
		die "cosign does not run from $TMP. If /tmp is mounted noexec, run the installer with TMPDIR set to a folder that allows it"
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

# fetch installs the named binaries into $BIN. A release's SHA256SUMS has its
# signature checked first, then each binary is checked against it. A folder
# without a signature was accepted with --unsigned, and is installed as it is.
fetch() {
	command -v curl >/dev/null 2>&1 || apt_install curl ca-certificates
	TMP="$(mktemp -d)"
	if [ -n "$BINARIES" ]; then
		step "Installing $* from $BINARIES"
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
			die "could not download $base/SHA256SUMS. Has Slipway $VERSION been released?"
		curl -fsSL -o "$TMP/SHA256SUMS.sigstore.json" "$base/SHA256SUMS.sigstore.json" ||
			die "release $VERSION has no signature ($base/SHA256SUMS.sigstore.json); not installing it"
		verify_sums
	fi
	for name in "$@"; do
		get "$name-linux-$ARCH" || die "could not get $name-linux-$ARCH; not installing it"
		cp "$TMP/$name-linux-$ARCH" "$TMP/$name"
	done
	for name in "$@"; do
		install -m 0755 "$TMP/$name" "$BIN/$name"
	done
	say "Installed $("$BIN/$1" -version 2>/dev/null || "$BIN/$1" version 2>/dev/null || echo "$1")."
}

# keep_release leaves a verified release's agents where slipd looks for them,
# with SHA256SUMS and its signature, so slipd can give them to the servers
# without reaching GitHub or Sigstore. Without them it downloads them then.
keep_release() {
	[ -n "$SIGNED" ] || return 0
	for a in amd64 arm64; do
		get "slip-agent-linux-$a" || {
			warn "slipd will download the agents when a server needs one"
			return 0
		}
	done
	dir="$SLIPD_DATA/releases/$VERSION"
	(
		umask 077
		mkdir -p "$dir"
		cp "$TMP/SHA256SUMS" "$TMP/SHA256SUMS.sigstore.json" "$TMP/slip-agent-linux-amd64" "$TMP/slip-agent-linux-arm64" "$dir/"
		chmod 0755 "$dir/slip-agent-linux-amd64" "$dir/slip-agent-linux-arm64"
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
POSTGRES_USER=slipway
POSTGRES_DB=slipway
POSTGRES_PASSWORD=$pg_password
EOF
	cat >"$ETC/slipd.env" <<EOF
# slipd's settings (slipd -help lists them). After a change: systemctl restart slipd
SLIPD_DATABASE_URL=postgres://slipway:$pg_password@127.0.0.1:$PG_PORT/slipway?sslmode=disable
SLIPD_DATA_DIR=$SLIPD_DATA
SLIPD_ADDR=127.0.0.1:7070
SLIPD_SOCKET=$SOCKET
SLIPD_AGENT_ADDR=:7443
SLIPD_ADVERTISE=$DOMAIN,localhost,127.0.0.1
SLIPD_PUBLIC_URL=https://$DOMAIN
SLIPD_ACME_EMAIL=$EMAIL
SLIPD_MASTER_KEY_FILE=$ETC/master.key
EOF
	cat >"$ETC/slip-agent.env" <<EOF
# slip-agent's settings on the control plane's server. After a change: systemctl restart slip-agent
SLIP_AGENT_DASHBOARD_DOMAIN=$DOMAIN
SLIP_AGENT_DASHBOARD_SOCKET=$SOCKET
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
	touch "$ETC/slip-agent.env"
	sed -i '/^SLIP_AGENT_EDGE_ADDRESS=/d' "$ETC/slip-agent.env"
	printf 'SLIP_AGENT_EDGE_ADDRESS=%s\n' "$ADDRESS" >>"$ETC/slip-agent.env"
}

# keep_beside saves --beside in the agent's settings; without it, they stay as
# they are.
keep_beside() {
	[ -n "$BESIDE" ] || return 0
	mkdir -p "$ETC"
	touch "$ETC/slip-agent.env"
	sed -i '/^SLIP_AGENT_BESIDE=/d' "$ETC/slip-agent.env"
	[ "$BESIDE" = none ] || printf 'SLIP_AGENT_BESIDE=%s\n' "$BESIDE" >>"$ETC/slip-agent.env"
}

# ---- services ----

start_postgres() {
	if docker inspect "$PG_CONTAINER" >/dev/null 2>&1; then
		docker start "$PG_CONTAINER" >/dev/null
	else
		step "Starting Postgres for slipd"
		docker run -d --name "$PG_CONTAINER" --restart unless-stopped \
			--log-driver json-file --log-opt max-size=10m --log-opt max-file=3 --oom-score-adj -500 \
			--env-file "$ETC/postgres.env" \
			-v slipway-postgres:/var/lib/postgresql/data \
			-p "127.0.0.1:$PG_PORT:5432" \
			"$PG_IMAGE" >/dev/null
	fi
	i=0
	# Over TCP: during its first start Postgres listens only on its socket.
	until docker exec "$PG_CONTAINER" pg_isready -q -h 127.0.0.1 -U slipway -d slipway >/dev/null 2>&1; do
		i=$((i + 1))
		[ "$i" -lt 90 ] || die "Postgres did not start; see: docker logs $PG_CONTAINER"
		sleep 1
	done
}

write_units() {
	if [ "$MODE" = "control-plane" ]; then
		cat >"$UNITS/slipd.service" <<EOF
[Unit]
Description=Slipway control plane (slipd)
Documentation=https://github.com/$REPO
After=network-online.target docker.service
Wants=network-online.target docker.service

[Service]
EnvironmentFile=$ETC/slipd.env
ExecStart=$BIN/slipd
Restart=always
RestartSec=3
OOMScoreAdjust=-500
LimitNOFILE=65536

[Install]
WantedBy=multi-user.target
EOF
	fi
	cat >"$UNITS/slip-agent.service" <<EOF
[Unit]
Description=Slipway node agent (slip-agent)
Documentation=https://github.com/$REPO
After=network-online.target docker.service
Wants=network-online.target docker.service

[Service]
EnvironmentFile=-$ETC/slip-agent.env
ExecStart=$BIN/slip-agent run --data-dir $AGENT_DATA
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

wait_slipd() {
	i=0
	until curl -fsS -o /dev/null http://127.0.0.1:7070/healthz 2>/dev/null; do
		i=$((i + 1))
		[ "$i" -lt 60 ] || die "slipd did not start; see: journalctl -u slipd"
		sleep 1
	done
}

join_local() {
	[ ! -f "$AGENT_DATA/node.json" ] || return 0
	step "Joining this server to the control plane"
	# shellcheck disable=SC1091
	token="$(set -a && . "$ETC/slipd.env" && set +a && "$BIN/slipd" admin join-token)" ||
		die "could not make a join token; see: journalctl -u slipd"
	"$BIN/slip-agent" join --server 127.0.0.1:7443 --token "$token" --data-dir "$AGENT_DATA" >/dev/null
}

open_firewall() {
	command -v ufw >/dev/null 2>&1 || return 0
	ufw status 2>/dev/null | grep -q "Status: active" || return 0
	for rule in "$@"; do
		ufw allow "$rule" >/dev/null
	done
	say "Opened $* in ufw."
}

# wait_dashboard waits for the edge proxy to serve the dashboard over HTTPS,
# which includes getting its certificate.
wait_dashboard() {
	insecure=""
	case "$DOMAIN" in *.localhost) insecure="-k" ;; esac
	at="$(setting "$ETC/slip-agent.env" SLIP_AGENT_EDGE_ADDRESS)"
	at="${at%%,*}"
	case "$at" in "") at="127.0.0.1" ;; *:*) at="[$at]" ;; esac
	i=0
	# shellcheck disable=SC2086
	until curl -fsS $insecure -o /dev/null --resolve "$DOMAIN:443:$at" "https://$DOMAIN/healthz" 2>/dev/null; do
		i=$((i + 1))
		if [ "$i" -ge 120 ]; then
			if [ -n "$(setting "$ETC/slip-agent.env" SLIP_AGENT_BESIDE)" ]; then
				warn "https://$DOMAIN does not answer yet. Check that its DNS points at this server: the other platform's proxy gets its certificate. Then see: journalctl -u slip-agent"
				return 0
			fi
			warn "https://$DOMAIN does not answer yet. Check that its DNS points at this server and ports 80 and 443 are open, then see: journalctl -u slip-agent"
			return 0
		fi
		sleep 1
	done
}

# ---- the two installs ----

install_control_plane() {
	upgrade=""
	[ ! -f "$ETC/slipd.env" ] || upgrade=1
	if [ -z "$upgrade" ]; then
		ports_free
		agent_port_free
	fi
	install_docker
	fetch slipd slip-agent slip
	if [ -z "$upgrade" ]; then
		pick_domain
		write_settings
	else
		DOMAIN="$(setting "$ETC/slip-agent.env" SLIP_AGENT_DASHBOARD_DOMAIN)"
		say "Upgrading; keeping the settings in $ETC."
		# Installs from before secrets were sealed: slipd makes the key here.
		[ -n "$(setting "$ETC/slipd.env" SLIPD_MASTER_KEY_FILE)" ] ||
			printf 'SLIPD_MASTER_KEY_FILE=%s\n' "$ETC/master.key" >>"$ETC/slipd.env"
	fi
	keep_address
	keep_beside
	start_postgres
	write_units
	if [ -n "$RESTORE" ]; then
		step "Restoring the control plane from its backup"
		# shellcheck disable=SC1091
		(set -a && . "$ETC/slipd.env" && set +a && "$BIN/slipd" restore) ||
			die "the restore did not finish. Fix what it says, run: sudo slipd restore, then run this installer again without --restore"
	fi
	step "Starting slipd"
	start slipd
	wait_slipd
	keep_release
	join_local
	start slip-agent
	open_firewall 80/tcp 443/tcp 443/udp 7443/tcp 51820/udp
	step "Waiting for https://$DOMAIN (the first certificate can take a minute)"
	wait_dashboard

	step "Slipway is running"
	say "Dashboard:  https://$DOMAIN"
	case "$BESIDE" in
	dokploy | coolify) say "Move apps:  open Move in there, and choose $(title "$BESIDE") on this server." ;;
	esac
	if [ -s "$SLIPD_DATA/setup-code" ]; then
		say "Setup code: $(cat "$SLIPD_DATA/setup-code")"
		say ""
		say "Open the dashboard and enter the setup code to make the owner account."
	fi
	if [ -s "$SLIPD_DATA/restore-notes.txt" ]; then
		cat "$SLIPD_DATA/restore-notes.txt"
		rm -f "$SLIPD_DATA/restore-notes.txt"
	else
		say "Turn on Settings → Backups → Backup of Slipway itself: if this server is lost, install.sh --restore rebuilds it from the backup."
		say "Until then, keep a copy of $ETC/master.key: the secrets in the database cannot be read without it."
	fi
	say "From your computer:  slip --server https://$DOMAIN login"
	say "Add a server:        slip token create, then run what it prints there."
}

install_node() {
	if [ ! -f "$AGENT_DATA/node.json" ]; then
		ports_free
	fi
	install_docker
	fetch slip-agent
	keep_address
	keep_beside
	write_units
	if [ ! -f "$AGENT_DATA/node.json" ]; then
		step "Joining $SERVER"
		"$BIN/slip-agent" join --server "$SERVER" --token "$TOKEN" --data-dir "$AGENT_DATA"
	else
		say "Already joined; upgrading slip-agent."
	fi
	start slip-agent
	open_firewall 80/tcp 443/tcp 443/udp 51820/udp
	step "This server is part of the cluster"
	say "It shows on the dashboard's Servers page, or with: slip nodes"
}

preflight
if [ "$MODE" = "join" ]; then
	install_node
else
	install_control_plane
fi

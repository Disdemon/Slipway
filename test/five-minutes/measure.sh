#!/bin/sh
# measure.sh times "fresh server to a live app over HTTPS" (ADR-046).
#
# Run it as root on a new Ubuntu 22.04/24.04 or Debian 12 server with a
# public address, nothing else installed:
#
#   curl -fsSL https://raw.githubusercontent.com/Disdemon/Slipway/main/test/five-minutes/measure.sh | sudo sh
#
# It runs the installer the way the docs say, makes the owner account,
# signs the CLI in, deploys an app with a domain and waits until that domain
# answers over HTTPS with a real certificate. Each stage's time is printed,
# then one JSON line for machines. It exits 1 if the whole run took longer
# than --budget seconds (300 by default), and 2 if a stage failed.
#
# Options:
#   --version vX.Y.Z   Slipway release to install (default: latest)
#   --ref REF          git ref to take install.sh from (default: main)
#   --domain NAME      dashboard domain; DNS must point here already
#                      (default: <ip>.sslip.io, as the installer does)
#   --image IMAGE      the app to deploy (default: nginx:1.27-alpine)
#   --budget SECONDS   fail above this (default: 300)
#
# The owner account it makes has a random password that is never shown:
# throw the server away afterwards.
set -eu

VERSION=latest
REF=main
DOMAIN=""
IMAGE="nginx:1.27-alpine"
BUDGET=300
REPO="Disdemon/Slipway"

while [ $# -gt 0 ]; do
	case "$1" in
	--version) VERSION="$2"; shift ;;
	--ref) REF="$2"; shift ;;
	--domain) DOMAIN="$2"; shift ;;
	--image) IMAGE="$2"; shift ;;
	--budget) BUDGET="$2"; shift ;;
	-h | --help) sed -n '2,24p' "$0"; exit 0 ;;
	*) echo "measure.sh: unknown argument: $1" >&2; exit 2 ;;
	esac
	shift
done

[ "$(id -u)" = 0 ] || { echo "measure.sh: run as root (sudo sh)" >&2; exit 2; }

now() { date +%s.%N; }
since() { awk -v a="$1" -v b="$2" 'BEGIN { printf "%.1f", b - a }'; }
say() { printf '\n==> %s\n' "$*"; }
fail() {
	printf '\nmeasure.sh: %s failed\n' "$1" >&2
	printf '{"ok":false,"failed":"%s","version":"%s"}\n' "$1" "$VERSION"
	exit 2
}

START=$(now)

# 1. Install, exactly as the docs say.
say "Installing Slipway $VERSION"
args="--version $VERSION"
[ -n "$DOMAIN" ] && args="$args --domain $DOMAIN"
# shellcheck disable=SC2086
curl -fsSL "https://raw.githubusercontent.com/$REPO/$REF/deploy/install.sh" | sh -s -- $args || fail install
INSTALLED=$(now)

# The installer's choice of domain, when none was given.
if [ -z "$DOMAIN" ]; then
	DOMAIN=$(sed -n 's|^SLIPD_PUBLIC_URL=https://||p' /etc/slipway/slipd.env)
fi
[ -n "$DOMAIN" ] || fail "reading the dashboard domain"

# 2. The owner account, from the server's shell, and the CLI signed in.
say "Making the owner account and signing in"
EMAIL="owner@example.com"
PASSWORD=$(head -c 32 /dev/urandom | base64 | tr -dc 'A-Za-z0-9' | head -c 24)
(
	set -a
	# shellcheck disable=SC1091 # written by the installer
	. /etc/slipway/slipd.env
	set +a
	printf '%s\n' "$PASSWORD" | /usr/local/bin/slipd admin create --email "$EMAIL" >/dev/null
) || fail "making the owner account"
printf '%s\n' "$PASSWORD" | slip --server "https://$DOMAIN" login --email "$EMAIL" --password-stdin >/dev/null || fail "signing in"
SIGNED_IN=$(now)

# 3. Deploy an app with a domain under the dashboard's. slip run returns
# once the new container passes its health check.
APP="hello.$DOMAIN"
say "Deploying $IMAGE at https://$APP"
slip --server "https://$DOMAIN" run --name hello --image "$IMAGE" --domain "$APP" >/dev/null || fail deploy
DEPLOYED=$(now)

# 4. The app answers over HTTPS, with a certificate curl trusts.
say "Waiting for https://$APP"
i=0
until curl -fsS -o /dev/null --max-time 5 "https://$APP/"; do
	i=$((i + 1))
	[ "$i" -lt 300 ] || fail "https"
	sleep 1
done
LIVE=$(now)

total=$(since "$START" "$LIVE")
printf '\n%-28s %8s\n' "Stage" "Seconds"
printf '%-28s %8s\n' "Install" "$(since "$START" "$INSTALLED")"
printf '%-28s %8s\n' "Owner account and sign-in" "$(since "$INSTALLED" "$SIGNED_IN")"
printf '%-28s %8s\n' "Deploy (health-checked)" "$(since "$SIGNED_IN" "$DEPLOYED")"
printf '%-28s %8s\n' "HTTPS answering" "$(since "$DEPLOYED" "$LIVE")"
printf '%-28s %8s\n' "Total" "$total"
printf '{"ok":true,"version":"%s","install":%s,"sign_in":%s,"deploy":%s,"https":%s,"total":%s,"budget":%s}\n' \
	"$VERSION" "$(since "$START" "$INSTALLED")" "$(since "$INSTALLED" "$SIGNED_IN")" \
	"$(since "$SIGNED_IN" "$DEPLOYED")" "$(since "$DEPLOYED" "$LIVE")" "$total" "$BUDGET"

if awk -v t="$total" -v b="$BUDGET" 'BEGIN { exit !(t > b) }'; then
	printf '\nOver budget: %ss > %ss\n' "$total" "$BUDGET" >&2
	exit 1
fi

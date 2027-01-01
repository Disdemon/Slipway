#!/bin/sh
# Checks that install.sh refuses a release it cannot trust, run by CI on a
# fresh runner: a release with no signature, one with a signature that is not
# one, and one whose "latest" leads nowhere. Nothing may be installed. A good
# signature can only be made by the release workflow, which checks install.sh's
# own cosign command on what it signs (.github/workflows/release.yml).
# Needs root, Docker, python3, free ports 80, 443 and 8099 on 127.0.0.1, and the internet
# (for the pinned cosign and Sigstore's trusted root).
# Usage: sudo deploy/test-verify.sh DIST
set -eu
dist="$(realpath "${1:?usage: test-verify.sh DIST}")"
arch="$(dpkg --print-architecture)"
site="$(mktemp -d)"
log="$(mktemp)"
trap 'kill "${server:-}" 2>/dev/null || true; rm -rf "$site" "$log"' EXIT

fail() {
	echo "FAIL: $*" >&2
	cat "$log" >&2
	echo "--- listening" >&2
	ss -Hltnp >&2 || true
	exit 1
}

# release NAME: a release of the built slip-agent, without a signature.
release() {
	mkdir -p "$site/releases/download/$1"
	cp "$dist/slip-agent-linux-$arch" "$site/releases/download/$1/"
	(cd "$site/releases/download/$1" && sha256sum -- "slip-agent-linux-$arch" >SHA256SUMS)
}
release v9.9.1
release v9.9.2
echo '{"mediaType":"application/vnd.dev.sigstore.bundle.v0.3+json"}' >"$site/releases/download/v9.9.2/SHA256SUMS.sigstore.json"

python3 -m http.server 8099 --bind 127.0.0.1 --directory "$site" >/dev/null 2>&1 &
server=$!
i=0
until curl -fsS -o /dev/null http://127.0.0.1:8099/; do
	i=$((i + 1))
	[ "$i" -lt 30 ] || fail "the test web server did not start"
	sleep 1
done

# refuses VERSION MESSAGE [ARGUMENTS...]: the installer must stop with MESSAGE.
refuses() {
	version="$1" message="$2"
	shift 2
	# --beside and --address do not go together.
	[ $# -gt 0 ] || set -- --address 127.0.0.1
	echo "--- $version $*"
	if SLIPWAY_RELEASES_URL=http://127.0.0.1:8099/releases sh deploy/install.sh join \
		--server slip.invalid:7443 --token none --version "$version" "$@" >"$log" 2>&1; then
		fail "install.sh installed $version"
	fi
	grep -q "$message" "$log" || fail "install.sh stopped on $version, but did not say: $message"
	[ ! -e /usr/local/bin/slip-agent ] || fail "slip-agent was installed"
}
refuses v9.9.1 "has no signature"
refuses v9.9.2 "does not check out"
refuses latest "there is no release\|could not look up"
refuses "../v1" "is not a release"
# From before --beside, which would go for the other proxy's ports.
refuses v0.4.1 "cannot run beside Dokploy yet" --beside dokploy

# A folder is no way around the check: without a signature it has to be asked
# for, and with one it has to check out.
# refuses_folder FOLDER MESSAGE [ARGUMENTS...]
refuses_folder() {
	folder="$1" message="$2"
	shift 2
	echo "--- --binaries $folder $*"
	if sh deploy/install.sh join --server slip.invalid:7443 --token none --address 127.0.0.1 --binaries "$folder" "$@" >"$log" 2>&1; then
		fail "install.sh installed $folder"
	fi
	grep -q -e "$message" "$log" || fail "install.sh stopped on $folder, but did not say: $message"
	[ ! -e /usr/local/bin/slip-agent ] || fail "slip-agent was installed"
}
refuses_folder "$dist" "pass --unsigned"
refuses_folder "$site/releases/download/v9.9.2" "with --version"
refuses_folder "$site/releases/download/v9.9.2" "does not check out" --version v9.9.2
refuses_folder "$site/releases/download/v9.9.2" "does not check out" --version v9.9.2 --unsigned
echo "PASS"

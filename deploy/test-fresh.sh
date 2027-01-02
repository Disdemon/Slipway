#!/bin/sh
# Runs deploy/test-install.sh on a new server with a Linux that CI's own machines
# do not have, or not as a customer gets it: a virtual machine from the image
# that Debian or Ubuntu make for clouds. It has no Docker yet, so the installer
# installs that too. Run by CI (see .github/workflows/systems.yml).
# Needs root, /dev/kvm, qemu-system-x86, qemu-utils and cloud-image-utils, about
# 12 GB of memory and 25 GB of disk, and BRANCH pushed to GitHub.
# Usage: sudo deploy/test-fresh.sh debian-12|debian-13|ubuntu-26.04 DIST BRANCH
set -eu
usage="usage: test-fresh.sh debian-12|debian-13|ubuntu-26.04 DIST BRANCH"
system="${1:?$usage}"
dist="${2:?$usage}"
branch="${3:?$usage}"
work="$(mktemp -d)"
trap 'kill "$(cat "$work/pid" 2>/dev/null)" 2>/dev/null || true; rm -rf "$work"' EXIT
step() { echo "--- $(date +%T) $*"; }
fail() {
	echo "FAIL: $*" >&2
	tail -n 60 "$work/console.log" >&2 2>/dev/null || true
	exit 1
}

case "$system" in
debian-12) from="https://cloud.debian.org/images/cloud/bookworm/latest" image="debian-12-genericcloud-amd64.qcow2" sums="SHA512SUMS" check="sha512sum" ;;
debian-13) from="https://cloud.debian.org/images/cloud/trixie/latest" image="debian-13-genericcloud-amd64.qcow2" sums="SHA512SUMS" check="sha512sum" ;;
ubuntu-26.04) from="https://cloud-images.ubuntu.com/releases/26.04/release" image="ubuntu-26.04-server-cloudimg-amd64.img" sums="SHA256SUMS" check="sha256sum" ;;
*) fail "$usage" ;;
esac

step "a new server with $system"
[ -c /dev/kvm ] || fail "this machine has no /dev/kvm"
curl -fsSL --retry 3 "$from/$image" -o "$work/$image"
curl -fsSL --retry 3 "$from/$sums" | grep -E "[ *]$image\$" >"$work/sums"
(cd "$work" && "$check" -c sums) || fail "the image is not what $from says"
qemu-img create -q -f qcow2 -F qcow2 -b "$work/$image" "$work/disk.qcow2" 40G
ssh-keygen -q -t ed25519 -N "" -f "$work/key"
cat >"$work/user-data" <<END
#cloud-config
hostname: fresh
disable_root: false
ssh_authorized_keys:
  - $(cat "$work/key.pub")
END
echo "{instance-id: fresh, local-hostname: fresh}" >"$work/meta-data"
cloud-localds "$work/seed.img" "$work/user-data" "$work/meta-data"
qemu-system-x86_64 -enable-kvm -cpu host -smp "$(nproc)" -m 11G -display none -daemonize -pidfile "$work/pid" -serial "file:$work/console.log" \
	-drive "file=$work/disk.qcow2,if=virtio,cache=unsafe,discard=unmap" -drive "file=$work/seed.img,if=virtio,format=raw,readonly=on" \
	-netdev user,id=net,ipv6=off,hostfwd=tcp:127.0.0.1:2222-:22 -device virtio-net-pci,netdev=net -device virtio-rng-pci
on() { ssh -q -i "$work/key" -p 2222 -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o ConnectTimeout=5 -o ServerAliveInterval=15 root@127.0.0.1 "$@"; }
i=0
until on true 2>/dev/null; do
	i=$((i + 1))
	[ "$i" -lt 90 ] || fail "the server never answered"
	sleep 2
done
# It exits with 2 if it only had something to remark.
on cloud-init status --wait >/dev/null || [ $? = 2 ] || fail "the server was not set up"
# shellcheck disable=SC2016 # expanded on the server
on '. /etc/os-release && echo "$PRETTY_NAME, Linux $(uname -r)"'
tar -cz --exclude=./.git --exclude=node_modules . | on "mkdir -p /dokforge && tar -xz -C /dokforge --no-same-owner"

step "a look at it, before anything is installed"
on "cd /dokforge && sh deploy/install.sh --check --binaries $dist --unsigned --domain dokforge.localhost" || fail "the look finds a problem on a new server"
if on "command -v docker" >/dev/null; then fail "Docker is there already, so nothing shows that the installer can install it"; fi

# What the test needs, but not the installer.
on "apt-get -o DPkg::Lock::Timeout=600 update -q >/dev/null && DEBIAN_FRONTEND=noninteractive apt-get -o DPkg::Lock::Timeout=600 install -yq jq curl >/dev/null" || fail "jq and curl"
# As deploy/ci-docker-mirror.sh has it, for the Docker that comes.
on "mkdir -p /etc/docker && echo '{\"registry-mirrors\":[\"https://mirror.gcr.io\"]}' >/etc/docker/daemon.json"

step "install and use DokForge on it"
on "cd /dokforge && GITHUB_REPOSITORY='${GITHUB_REPOSITORY:-}' sh deploy/test-install.sh $dist '$branch'" || fail "$system"
step "$system works"

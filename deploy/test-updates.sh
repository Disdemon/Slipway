#!/bin/sh
# Installs system updates for real, in containers of old Debian and Ubuntu
# images: what the agent does when an admin clicks Install. Needs Go and
# Docker. See internal/sysupdate/real_test.go.
set -eu

dir="$(mktemp -d)"
trap 'rm -rf "$dir"' EXIT
CGO_ENABLED=0 GOOS=linux go test -c -o "$dir/sysupdate.test" ./internal/sysupdate
for image in debian:12.5-slim ubuntu:jammy-20240111 ubuntu:noble-20240605; do
	echo "== $image"
	docker run --rm -e DOKFORGE_UPDATE_THIS_SYSTEM=yes -v "$dir/sysupdate.test:/sysupdate.test:ro" \
		"$image" /sysupdate.test -test.v -test.timeout 15m -test.run '^TestRealSystem$'
done
echo "Every image updated."

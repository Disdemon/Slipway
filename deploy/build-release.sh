#!/bin/sh
# Builds release binaries into the folder given (default dist), with
# SHA256SUMS and a copy of the installer. The dashboard must be built first
# (make web). VERSION names the release; it defaults to git describe.
set -eu
out="${1:-dist}"
version="${VERSION:-$(git describe --tags --always --dirty 2>/dev/null || echo dev)}"
commit="$(git rev-parse --short HEAD 2>/dev/null || echo none)"
date="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
pkg="github.com/Disdemon/DokForge/internal/version"
ldflags="-s -w -X $pkg.Version=$version -X $pkg.Commit=$commit -X $pkg.Date=$date"

rm -rf "$out"
mkdir -p "$out"
build() { # GOOS GOARCH command [suffix]
	CGO_ENABLED=0 GOOS="$1" GOARCH="$2" go build -trimpath -ldflags "$ldflags" -o "$out/$3-$1-$2${4:-}" "./cmd/$3"
}
for arch in amd64 arm64; do
	build linux "$arch" dokd
	build linux "$arch" dok-agent
	build linux "$arch" dok
	build darwin "$arch" dok
done
build windows amd64 dok .exe
cp deploy/install.sh "$out/install.sh"
(cd "$out" && sha256sum -- * >SHA256SUMS)
echo "Built $version into $out:"
ls -l "$out"

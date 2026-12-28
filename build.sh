#!/usr/bin/env bash
# Baut alle Release-Binaries nach dist/. Aufruf: ./build.sh [Version]
set -euo pipefail
cd "$(dirname "$0")"
version=${1:-dev}
rm -rf dist
mkdir dist

build() { # Name GOARCH [GOARM]
	CGO_ENABLED=0 GOOS=linux GOARCH=$2 GOARM=${3:-} go build -trimpath \
		-ldflags "-s -w -X main.version=$version" -o "dist/jellyfin-dlna_linux_$1" ./cmd/jellyfin-dlna
}
build arm64 arm64
build armv7 arm 7
build armv6 arm 6
build amd64 amd64

cp deploy/* dist/
cd dist
sha256sum -- * >../SHA256SUMS.tmp
mv ../SHA256SUMS.tmp SHA256SUMS
ls -l

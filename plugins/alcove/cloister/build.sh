#!/usr/bin/env bash
# Builds the cloister sidecar into bin/ before `dovetail pack`:
#   bin/cloister-sidecar.exe     windows/amd64
#   bin/cloister-sidecar-darwin  macOS universal (arm64 + amd64); sign it with a
#                                Developer ID on a Mac before release
#   bin/cloister-sidecar-linux   linux/amd64, for end-to-end runs on Linux only
set -euo pipefail
HERE=$(cd "$(dirname "$0")" && pwd)
ROOT=$(cd "$HERE/../../.." && pwd)
VERSION=$(node -p "require('$HERE/package.json').version")
cd "$ROOT"
mkdir -p "$HERE/bin"
build() { CGO_ENABLED=0 GOOS=$1 GOARCH=$2 go build -trimpath -ldflags "-s -w -X main.version=$VERSION" -o "$3" ./plugins/alcove/cloister/sidecar; }
build windows amd64 "$HERE/bin/cloister-sidecar.exe"
build linux amd64 "$HERE/bin/cloister-sidecar-linux"
TMP=$(mktemp -d)
trap 'rm -rf "$TMP"' EXIT
build darwin arm64 "$TMP/arm64"
build darwin amd64 "$TMP/amd64"
go run ./tools/machofat -o "$HERE/bin/cloister-sidecar-darwin" "$TMP/arm64" "$TMP/amd64"

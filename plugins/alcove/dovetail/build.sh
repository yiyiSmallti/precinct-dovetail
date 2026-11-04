#!/usr/bin/env bash
# Builds the market sidecar into bin/ before `dovetail pack`:
#   bin/dovetail-sidecar.exe     windows/amd64
#   bin/dovetail-sidecar-darwin  macOS universal (arm64 + amd64); sign it with a
#                                Developer ID on a Mac before release
# No Linux sidecar: Alcove does not ship on Linux, and the package rides in its installer.
# DOVETAIL_DEFAULT_INDEX bakes in the index the market reads until the user sets one;
# DOVETAIL_VERSION overrides the version reported in ready (tools/dev-market.sh).
set -euo pipefail
HERE=$(cd "$(dirname "$0")" && pwd)
ROOT=$(cd "$HERE/../../.." && pwd)
VERSION=${DOVETAIL_VERSION:-$(node -p "require('$HERE/package.json').version")}
cd "$ROOT"
STAGE=$(mktemp -d)
trap 'rm -rf "$STAGE"' EXIT
rm -rf "$HERE/bin" && mkdir -p "$HERE/bin"
LDFLAGS="-s -w -X main.version=$VERSION -X main.defaultIndex=${DOVETAIL_DEFAULT_INDEX:-}"
build() { CGO_ENABLED=0 GOOS=$1 GOARCH=$2 go build -trimpath -ldflags "$LDFLAGS" -o "$3" ./plugins/alcove/dovetail/sidecar; }
build windows amd64 "$HERE/bin/dovetail-sidecar.exe"
build darwin arm64 "$STAGE/arm64"
build darwin amd64 "$STAGE/amd64"
go run ./tools/machofat -o "$HERE/bin/dovetail-sidecar-darwin" "$STAGE/arm64" "$STAGE/amd64"

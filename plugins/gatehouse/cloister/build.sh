#!/usr/bin/env bash
# Builds the plugin executables into bin/ before `dovetail pack`.
set -euo pipefail
HERE=$(cd "$(dirname "$0")" && pwd)
ROOT=$(cd "$HERE/../../.." && pwd)
cd "$ROOT"
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -o "$HERE/bin/gatehouse-cloister" ./plugins/gatehouse/cloister/sidecar
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -o "$HERE/bin/gatehouse-cloister.exe" ./plugins/gatehouse/cloister/sidecar

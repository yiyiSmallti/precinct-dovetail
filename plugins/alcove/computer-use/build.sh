#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")"
mkdir -p dist
cp ../../../sdk/alcove-mcp/{stdio,cua,client}.mjs server.mjs desktop.mjs driver.mjs consent.mjs dist/
bash bundle-driver.sh "${1:-}"
if [[ -n "${COMPUTER_USE_MAC_BINARY:-}" ]]; then
  install -m 755 "$COMPUTER_USE_MAC_BINARY" dist/alcove-desktop-macos
elif [[ $(uname -s) == Darwin ]]; then
  native/build-mac.sh "$PWD/dist/alcove-desktop-macos"
elif [[ ${1:-} != --windows-test ]]; then
  echo "Set COMPUTER_USE_MAC_BINARY to the output of native/build-mac.sh on a Mac" >&2
  exit 1
fi
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -mod=readonly -trimpath \
  -ldflags '-s -w -H windowsgui' -o dist/alcove-desktop.exe ./native/windows

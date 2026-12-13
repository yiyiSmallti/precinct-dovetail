#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")"
out=${1:?pass output path}
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
for arch in arm64 x86_64; do
  swiftc -parse-as-library -O -target "$arch-apple-macos13.0" -module-cache-path "$work/cache" desktop.swift -o "$work/$arch"
done
lipo -create "$work/arm64" "$work/x86_64" -output "$out"
codesign --force --sign "${ALCOVE_SIGN:--}" --options runtime "$out"
codesign --verify --strict "$out"

#!/usr/bin/env bash
# Bundle the upstream CLI, not a Node addon. Alcove signs its Node runtime with
# library validation enabled. Each target uses a dedicated stdio process.
set -euo pipefail
cd "$(dirname "$0")"
version=0.73.7
cache=${CUA_BUILD_CACHE:-"$PWD/../../../dist/cua-cache"}
mkdir -p "$cache" dist/cua
fetch() {
  local file=cua-driver-rs-$version-$1
  archive="$cache/$file"
  if [[ ! -f "$archive" ]]; then
    curl --fail --location --silent --show-error --retry 3 \
      "https://github.com/trycua/cua/releases/download/cua-driver-rs-v$version/$file" -o "$archive.part"
    mv "$archive.part" "$archive"
  fi
  node --input-type=module - "$archive" "$2" <<'JS'
import { createHash } from 'node:crypto'
import { createReadStream } from 'node:fs'
const hash = createHash('sha256')
for await (const part of createReadStream(process.argv[2])) hash.update(part)
if (hash.digest('hex') !== process.argv[3]) throw new Error('Cua release SHA-256 mismatch: ' + process.argv[2])
JS
}

if [[ ${1:-} != --windows-test ]]; then
  fetch darwin-universal.tar.gz fddbfc2f633e6d9309bc75ef7fd4211368f4ca732cf0dcaccd5c4d5e49b0551c
  mkdir -p dist/cua/darwin
  tar -xzf "$archive" --strip-components=1 -C dist/cua/darwin \
    cua-driver-rs-"$version"-darwin-universal/{cua-driver,LICENSE,THIRD_PARTY_NOTICES.md}
  mv dist/cua/darwin/{LICENSE,THIRD_PARTY_NOTICES.md} dist/cua/
  for arch in arm64 x64; do
    if [[ $arch == arm64 ]]; then
      fetch linux-arm64-binary.tar.gz 78fb9aa5808d9957a5d2fa1f6d65bd490ca1a724806760a71d38c51afd26d680
    else
      fetch linux-x86_64-binary.tar.gz dd1fe766084961b7b13117b87321d7fc501ace870eb2d50330ef94921ba1081e
    fi
    mkdir -p "dist/cua/linux-$arch"
    tar -xzf "$archive" -C "dist/cua/linux-$arch" cua-driver
  done
fi
for arch in arm64 x64; do
  if [[ $arch == arm64 ]]; then
    fetch windows-arm64-binary.zip 61699be20963de8b535d60717da7c5205e416656da2d4e112dd13ccf46590190
  else
    fetch windows-x86_64-binary.zip 6c631eabe1504c613d16567a2df245c441a7f37f11ca7818416e5085f9b2d8c3
  fi
  mkdir -p "dist/cua/win32-$arch"
  if command -v unzip >/dev/null; then
    unzip -oq "$archive" cua-driver.exe cua-driver-uia.exe -d "dist/cua/win32-$arch"
  else
    # Windows Git Bash does not include unzip. Extract only the two executables.
    python - "$archive" "dist/cua/win32-$arch" <<'PYTHON'
import sys, zipfile
with zipfile.ZipFile(sys.argv[1]) as archive:
    for binary in ("cua-driver.exe", "cua-driver-uia.exe"):
        archive.extract(binary, sys.argv[2])
PYTHON
  fi
done

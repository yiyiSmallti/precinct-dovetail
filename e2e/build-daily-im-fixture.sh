#!/usr/bin/env bash
# Build the real daily package and a separate fixture package for the running OS.
set -euo pipefail
ROOT=$(cd -- "$(dirname -- "$0")/.." && pwd)
if [[ $# != 1 || -e $1 ]]; then
  echo "Usage: $0 <new-output-directory>" >&2
  exit 2
fi
mkdir -p -- "$1"
DEST=$(cd -- "$1" && pwd)
TMP=$(mktemp -d)
trap 'rm -rf -- "$TMP"' EXIT
cd "$ROOT"
go build -o "$TMP/dovetail" ./registry/cli
plugins/alcove/daily/build.sh
PACKAGE="$ROOT/plugins/alcove/daily"
"$TMP/dovetail" pack "$PACKAGE" -o "$DEST"
cp -R "$PACKAGE" "$TMP/daily-fixture"
case "$(go env GOOS)" in
  darwin) BIN=daily-sidecar-darwin ;;
  linux) BIN=daily-sidecar-linux ;;
  windows) BIN=daily-sidecar.exe ;;
  *) echo "Unsupported test OS" >&2; exit 2 ;;
esac
version=$(node -p 'require(process.argv[1]).version' "$PACKAGE/package.json")
cp "$ROOT/e2e/fixtures/daily-im-transport.go.txt" "$TMP/daily-im-transport.go"
python3 - "$PACKAGE/sidecar/zz_fixture_im.go" "$TMP" <<'PY'
import json
import pathlib
import sys

destination, temp = sys.argv[1:]
base = pathlib.Path(temp)
(base / "overlay.json").write_text(json.dumps({
    "Replace": {destination: str(base / "daily-im-transport.go")}
}))
PY
rm -- "$TMP/daily-fixture/bin/$BIN"
CGO_ENABLED=0 go build -overlay "$TMP/overlay.json" -trimpath \
  -ldflags "-s -w -X main.version=$version" \
  -o "$TMP/daily-fixture/bin/$BIN" ./plugins/alcove/daily/sidecar
"$TMP/dovetail" pack "$TMP/daily-fixture" -o "$DEST/test-fixture"

#!/usr/bin/env bash
# Prepares the package before `dovetail pack`:
#   node_modules/@precinct/daily-tools  the engine, bundled (bundleDependencies) so that installing this package needs
#                             no registry that hosts @precinct packages; its own dependencies are nested under it
#   cordis.patch.yml          the engine's patch followed by daily.patch.yml (the daily profile's restrictions)
# and builds the sidecar into bin/:
#   bin/daily-sidecar.exe     windows/amd64
#   bin/daily-sidecar-darwin  macOS universal (arm64 + amd64); sign it with a
#                             Developer ID on a Mac before release
#   bin/daily-sidecar-linux   linux/amd64, for end-to-end runs on Linux only
set -euo pipefail
# Git Bash on Windows (MSYS): node is a Windows program and needs C:/… paths, npm and pnpm are the .cmd shims, and GNU
# tar is told that C: is not a remote host. Elsewhere npath is the identity and the plain commands run.
npath() { printf '%s' "$1"; }
NPM=npm
PNPM=pnpm
TAR=(tar)
case "$(uname -s)" in
MINGW* | MSYS* | CYGWIN*)
  npath() { cygpath -m "$1"; }
  if command -v npm.cmd >/dev/null 2>&1; then NPM=npm.cmd; fi
  if command -v pnpm.cmd >/dev/null 2>&1; then PNPM=pnpm.cmd; fi
  if tar --version 2>/dev/null | grep -q 'GNU tar'; then TAR=(tar --force-local); fi
  ;;
esac
HERE=$(cd "$(dirname "$0")" && pwd)
ROOT=$(cd "$HERE/../../.." && pwd)
N_HERE=$(npath "$HERE")
N_ROOT=$(npath "$ROOT")
VERSION=$(node -p "require('$N_HERE/package.json').version")
cd "$ROOT"

# The engine, at the version this package depends on.
WANT=$(node -p "require('$N_HERE/package.json').dependencies['@precinct/daily-tools']")
HAVE=$(node -p "require('$N_ROOT/bundles/daily-tools/package.json').version")
[ "$WANT" = "$HAVE" ] || { echo "daily depends on daily-tools $WANT but bundles/daily-tools is $HAVE" >&2; exit 1; }
(cd bundles/daily-tools && "$PNPM" install --frozen-lockfile --silent && "$PNPM" run --silent build)
STAGE=$(mktemp -d)
trap 'rm -rf "$STAGE"' EXIT
(cd bundles/daily-tools && "$PNPM" pack --pack-destination "$(npath "$STAGE")" >/dev/null)
ENGINE="$HERE/node_modules/@precinct/daily-tools"
rm -rf "$HERE/node_modules"
mkdir -p "$ENGINE"
"${TAR[@]}" -xzf "$STAGE"/precinct-daily-tools-*.tgz -C "$ENGINE" --strip-components=1
# Runtime dependencies only; the dsh packages are peers, resolved from the profile. Installed from a manifest that lists
# nothing else, so the bundled package.json stays as packed.
mkdir "$STAGE/deps"
node -e "const p=require('$(npath "$ENGINE")/package.json'); require('fs').writeFileSync('$(npath "$STAGE")/deps/package.json', JSON.stringify({name:'deps',private:true,dependencies:p.dependencies||{}}))"
(cd "$STAGE/deps" && "$NPM" install --ignore-scripts --no-package-lock --no-audit --no-fund --silent)
mv "$STAGE/deps/node_modules" "$ENGINE/node_modules"
{ cat bundles/daily-tools/cordis.patch.yml; echo; echo "# ---- plugins/alcove/daily/daily.patch.yml ----"; cat "$HERE/daily.patch.yml"; } > "$HERE/cordis.patch.yml"

mkdir -p "$HERE/bin"
build() { CGO_ENABLED=0 GOOS=$1 GOARCH=$2 go build -trimpath -ldflags "-s -w -X main.version=$VERSION" -o "$3" ./plugins/alcove/daily/sidecar; }
build windows amd64 "$HERE/bin/daily-sidecar.exe"
build linux amd64 "$HERE/bin/daily-sidecar-linux"
build darwin arm64 "$STAGE/arm64"
build darwin amd64 "$STAGE/amd64"
go run ./tools/machofat -o "$HERE/bin/daily-sidecar-darwin" "$STAGE/arm64" "$STAGE/amd64"

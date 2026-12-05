#!/usr/bin/env bash
# Build the standalone Alcove package and the cloud dsh bundle.
set -Eeuo pipefail
trap 'echo "daily/build.sh: failed at line $LINENO: $BASH_COMMAND" >&2' ERR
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
VERSION=$(node -p "require(process.argv[1]).version" "$N_HERE/package.json")
cd "$ROOT"

OUT=${1:-"$HERE/dist"}
mkdir -p "$OUT"
OUT=$(cd "$OUT" && pwd)
TOOLS="$ROOT/bundles/daily-tools"
STAGE=$(mktemp -d)
trap 'rm -rf "$STAGE"' EXIT
(cd "$TOOLS" && "$PNPM" install --frozen-lockfile --silent && "$PNPM" run --silent build)
for file in engine/engine.mjs engine/mcp.mjs; do
  [ -s "$TOOLS/$file" ] || { echo "missing daily-tools build output: $file" >&2; exit 1; }
done
cp -R "$TOOLS/engine" "$STAGE/engine"
for asset in prompts skills locale; do
  rm -rf "$STAGE/engine/$asset"
  cp -R "$TOOLS/$asset" "$STAGE/engine/"
done
# packageRoot() locates the engine assets by their owning package name.
node -e 'const {name,version,type} = require(process.argv[1]); console.log(JSON.stringify({name,version,type}))' \
  "$(npath "$TOOLS/package.json")" > "$STAGE/engine/package.json"
cp "$TOOLS/LICENSE.dsh-superagent-prototype" "$STAGE/engine/"
rm -rf "$HERE/engine"
mv "$STAGE/engine" "$HERE/engine"

mkdir -p "$HERE/bin"
build() { CGO_ENABLED=0 GOOS=$1 GOARCH=$2 go build -trimpath -ldflags "-s -w -X main.version=$VERSION" -o "$3" ./plugins/alcove/daily/sidecar; }
build windows amd64 "$HERE/bin/daily-sidecar.exe"
build linux amd64 "$HERE/bin/daily-sidecar-linux"
build darwin arm64 "$STAGE/arm64"
build darwin amd64 "$STAGE/amd64"
go run ./tools/machofat -o "$HERE/bin/daily-sidecar-darwin" "$STAGE/arm64" "$STAGE/amd64"

# Stage the legacy cloud bundle separately so its manifest and node_modules
# never become part of the standalone package.
DSH="$STAGE/dsh"
ENGINE="$DSH/node_modules/@precinct/daily-tools"
mkdir -p "$ENGINE" "$STAGE/deps" "$STAGE/out"
(cd "$TOOLS" && "$PNPM" pack --pack-destination "$(npath "$STAGE")" >/dev/null)
"${TAR[@]}" -xzf "$STAGE"/precinct-daily-tools-*.tgz -C "$ENGINE" --strip-components=1
node - "$(npath "$ENGINE")" "$(npath "$DSH")" "$N_HERE" <<'JS'
const fs = require('node:fs')
const [engine, dsh, plugin] = process.argv.slice(2)
const tools = require(engine + '/package.json')
const { name, version, license } = require(plugin + '/package.json')
const write = (dir, json) => fs.writeFileSync(dir + '/package.json', JSON.stringify(json, null, 2))
write(dsh, { name, version, license, files: ['cordis.patch.yml'],
  engines: { dsh: tools.engines.dsh }, dsh: { bundle: { patch: './cordis.patch.yml' } },
  dependencies: { [tools.name]: tools.version }, bundleDependencies: [tools.name] })
JS
# Pack the exact production dependencies used by the engine build. A hoisted
# install keeps the dsh bundle self-contained. Copies, not store hard links:
# GNU tar archives files sharing an inode as link entries, which installers drop.
cp "$TOOLS/package.json" "$TOOLS/pnpm-lock.yaml" "$STAGE/deps/"
(cd "$STAGE/deps" && "$PNPM" install --prod --prefer-offline --frozen-lockfile --node-linker=hoisted --package-import-method=copy --ignore-scripts --reporter=append-only >&2)
if [ -d "$STAGE/deps/node_modules" ]; then mv "$STAGE/deps/node_modules" "$ENGINE/node_modules"; fi
{ cat "$TOOLS/cordis.patch.yml"; echo; cat "$HERE/daily.patch.yml"; } > "$DSH/cordis.patch.yml"
pack() { (cd "$1" && "$NPM" pack --ignore-scripts --loglevel=error --pack-destination "$(npath "$STAGE/out")" >/dev/null); }
# The cloud bundle is archived directly: npm 11 on the CI runners aborts with "Exit handler never called!" while
# packing its bundled node_modules. npm's own layout is every file under package/.
mkdir -p "$STAGE/tar" && mv "$DSH" "$STAGE/tar/package"
COPYFILE_DISABLE=1 "${TAR[@]}" -czf "$(npath "$STAGE/out/precinct-daily-dsh-$VERSION.tgz")" -C "$(npath "$STAGE/tar")" package
pack "$HERE"
mv "$STAGE/out/"*.tgz "$OUT/"

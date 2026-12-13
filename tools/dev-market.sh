#!/usr/bin/env bash
# Serves a local plugin market for trying Alcove's market by hand: builds and
# packs the Alcove plugins in this repo, signs them, publishes a site and
# serves it over HTTP. In Alcove, set the market's index to the printed URL.
#   tools/dev-market.sh [port]       default 8787, 127.0.0.1 only
#   PRECINCT_SIGNING_KEY  signing key; default the first-party key on the release
#                         Mac, the one release builds of Alcove trust
#   DOVETAIL_VERSION      also publish the market itself at this version, to try
#                         a self-update in place; needs an isolated ALCOVE_DATA_DIR
#   DEV_MARKET_DIR        keep the site here instead of a temp dir removed on exit
set -euo pipefail
ROOT=$(cd "$(dirname "$0")/.." && pwd)
PORT=${1:-8787}
KEY=${PRECINCT_SIGNING_KEY:-$HOME/.precinct/keys/precinct-first-party.key}
[ -f "$KEY" ] || { echo "no signing key at $KEY" >&2; exit 1; }
if lsof -nP -iTCP:"$PORT" -sTCP:LISTEN >/dev/null 2>&1; then
  echo "port $PORT is in use:" >&2; lsof -nP -iTCP:"$PORT" -sTCP:LISTEN >&2; exit 1
fi
W=$(mktemp -d); trap 'rm -rf "$W"' EXIT
SITE=${DEV_MARKET_DIR:-$W/site}
DT="$W/dovetail"; (cd "$ROOT" && go build -o "$DT" ./registry/cli)

for p in daily cloister dovetail browser computer-use; do
  "$ROOT/plugins/alcove/$p/build.sh" >/dev/null
  "$DT" pack "$ROOT/plugins/alcove/$p" -o "$W/out" >/dev/null
done
if [ -n "${DOVETAIL_VERSION:-}" ]; then
  # A hand-published higher version can leave a local install above what the
  # installed Alcove ships (the 0.1.2 on a dev machine that outran the repo's
  # 0.1.0), so only do this against a throwaway Alcove profile.
  if [ -z "${ALCOVE_DATA_DIR:-}" ]; then
    echo "dev-market: set ALCOVE_DATA_DIR to a throwaway Alcove profile to try a DOVETAIL_VERSION self-update; refusing to touch the real data dir" >&2
    exit 1
  fi
  checked_in=$(node -p "require('$ROOT/plugins/alcove/dovetail/package.json').version")
  if [ "$DOVETAIL_VERSION" != "$checked_in" ] && [ "$(printf '%s\n%s\n' "$checked_in" "$DOVETAIL_VERSION" | sort -V | tail -n1)" = "$DOVETAIL_VERSION" ]; then
    echo "dev-market: warning: publishing dovetail $DOVETAIL_VERSION above the checked-in $checked_in; keep it to $ALCOVE_DATA_DIR" >&2
  fi
  # A copy of the market at another version, its sidecar reporting that version.
  DOVETAIL_VERSION=$DOVETAIL_VERSION "$ROOT/plugins/alcove/dovetail/build.sh" >/dev/null
  mkdir -p "$W/bump" && cp -R "$ROOT/plugins/alcove/dovetail/"{bin,README.md,package.json} "$W/bump/"
  node -e "const f='$W/bump/package.json',p=require(f);p.version='$DOVETAIL_VERSION';require('fs').writeFileSync(f,JSON.stringify(p,null,2)+'\n')"
  "$DT" pack "$W/bump" -o "$W/out" >/dev/null
  "$ROOT/plugins/alcove/dovetail/build.sh" >/dev/null   # leave bin/ at the checked-in version
fi
for f in "$W"/out/*.tgz; do "$DT" sign "$f" -key "$KEY" >/dev/null; done
"$DT" publish "$W"/out/*.tgz -dir "$SITE" -key "$KEY"

echo "market: http://127.0.0.1:$PORT/   (site $SITE; Ctrl-C to stop)"
cd "$SITE" && python3 -m http.server "$PORT" --bind 127.0.0.1

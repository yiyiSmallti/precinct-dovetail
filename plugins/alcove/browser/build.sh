#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")"
npm ci --ignore-scripts --no-audit --no-fund
mkdir -p dist
cp ../../../sdk/alcove-mcp/{stdio,cua,client}.mjs server.mjs dist/

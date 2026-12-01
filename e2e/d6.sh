#!/usr/bin/env bash
set -euo pipefail
root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
output="${1:-$(mktemp -d "${TMPDIR:-/tmp}/dovetail-d6-report.XXXXXX")/D6.json}"
mkdir -p "$(dirname "$output")"
export D6_REPORT="$(cd "$(dirname "$output")" && pwd)/$(basename "$output")"
cd "$root/bundles/daily-tools"
pnpm exec vitest run --config e2e/d6.config.ts
printf 'D6 report: %s\n' "$D6_REPORT"

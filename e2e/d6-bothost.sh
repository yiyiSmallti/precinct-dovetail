#!/usr/bin/env bash
set -euo pipefail
root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
bin="${D6_PG_BIN:-$(pg_config --bindir)}"
work="$(mktemp -d "${TMPDIR:-/tmp}/dovetail-d6-bothost.XXXXXX")"
cleanup() {
  if [[ -e "$work/db/postmaster.pid" ]]; then "$bin/pg_ctl" -D "$work/db" -m immediate stop >/dev/null; fi
  rm -rf "$work"
}
trap cleanup EXIT
mkdir "$work/socket"
"$bin/initdb" -D "$work/db" --username=d6 --auth=trust >"$work/initdb.log"
"$bin/pg_ctl" -D "$work/db" -l "$work/postgres.log" -o "-k $work/socket -h ''" -w start
export D6_DATABASE_URL="postgresql://d6@localhost/postgres?host=$(node -p 'encodeURIComponent(process.argv[1])' "$work/socket")"
output="${1:-$(mktemp -d "${TMPDIR:-/tmp}/dovetail-d6-report.XXXXXX")/D6-Bothost.json}"
mkdir -p "$(dirname "$output")"
export D6_BOTHOST_REPORT="$(cd "$(dirname "$output")" && pwd)/$(basename "$output")"
cd "$root/bundles/daily-tools"
pnpm exec vitest run --config e2e/d6.config.ts e2e/d6-bothost.spec.ts
printf 'D6 Bothost report: %s\n' "$D6_BOTHOST_REPORT"

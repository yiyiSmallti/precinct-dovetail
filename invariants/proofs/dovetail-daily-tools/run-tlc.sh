#!/usr/bin/env bash
# 逐条检查 TLA+ 规格里的不变量（TLC 遇到第一个违反就停，所以每条单独跑），打印每条的结果与最短反例轨迹的动作序列。
# 用法：./run-tlc.sh TicketSplit Inv1 Inv2 ...   （默认 TLC jar：/home/user/tools/tla2tools.jar）
set -euo pipefail
cd "$(dirname "$0")"
spec=$1; shift
jar=${TLA2TOOLS:-/home/user/tools/tla2tools.jar}
for inv in "$@"; do
  cfg=$(mktemp --suffix=.cfg -p .)
  grep -v '^INVARIANT' "$spec.cfg" > "$cfg"
  echo "INVARIANT $inv" >> "$cfg"
  meta=$(mktemp -d)
  out=$(java -XX:+UseParallelGC -cp "$jar" tlc2.TLC -workers 1 -deadlock -metadir "$meta" -config "$cfg" "$spec.tla" 2>&1 || true)
  rm -rf "$cfg" "$meta" "${spec}"_TTrace_*
  if grep -q "No error has been found" <<<"$out"; then
    echo "$inv: 成立（$(grep -o '[0-9,]* distinct states found' <<<"$out")）"
  elif grep -q "is violated" <<<"$out"; then
    echo "$inv: 违反；最短轨迹：$(grep -o '^State [0-9]*: <[A-Za-z]*([^)]*)\|^State [0-9]*: <[A-Za-z]*' <<<"$out" | sed 's/^State [0-9]*: <//' | tr '\n' ' ')"
  else
    echo "$inv: TLC 出错"; echo "$out" | tail -20
  fi
done

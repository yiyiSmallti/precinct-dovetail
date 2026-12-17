#!/usr/bin/env bash
# D2 daily 附件：真实的 daily 边车按 Alcove 的方式收一条带两个附件的输入，两个文件名只差大小写（a/Report.txt、b/report.txt）。
# macOS、Windows 默认的文件系统不分大小写：两个副本必须是两个文件，各自内容不变，列给主会话的路径各指各的；重发同一输入不多出文件。
# 再发一条带两个 255 字节同名附件的输入：编号后的副本名仍不超过 255 字节，都存得下。
# 用法：e2e/d2-daily-attachments.sh   依赖：go、node。写出 e2e/report/D2-daily-attachments.md。
set -euo pipefail
ROOT=$(cd "$(dirname "$0")/.." && pwd)
W=$(mktemp -d)
trap 'rm -rf "$W"' EXIT
REPORT="$ROOT/e2e/report/D2-daily-attachments.md"; mkdir -p "$(dirname "$REPORT")"
(cd "$ROOT" && go build -o "$W/daily-sidecar" ./plugins/alcove/daily/sidecar)
OUT=$(node "$ROOT/e2e/d2-daily-attachments.mjs" "$W/daily-sidecar" "$W/run")
FS=$( [ -e "$W/run/a/report.txt" ] && echo "不分大小写" || echo "分大小写" )
RESULT=$(node -e '
const r = JSON.parse(process.argv[1])
const kept = Object.entries(r.kept)
const upper = kept.find(([, t]) => t.includes("upper-case")), lower = kept.find(([, t]) => t.includes("lower-case"))
const paths = [...r.listed.matchAll(/— ([^\\]+?)(?=\\n|$)/g)].map(m => m[1])
const ok = kept.length === 2 && !!upper && !!lower && upper[0] !== lower[0] && paths.length === 2 && paths[0] !== paths[1]
  && paths[0].endsWith(upper[0]) && paths[1].endsWith(lower[0]) && r.listed.includes("- Report.txt —") && r.listed.includes("- report.txt —")
const longOk = r.longKept.length === 2 && r.longKept.every(f => f.bytes <= 255 && f.ext) && r.longKept[0].text !== r.longKept[1].text
console.log(JSON.stringify({ ok: ok && longOk, files: kept.map(([n, t]) => `${n}：${t.trim()}`), listed: r.listed.replace(/\\n/g, " / "),
  long: r.longKept.map(f => `${f.bytes} 字节、${f.ext ? "保留 .txt" : "丢了扩展名"}：${f.text}`) }))
' "$OUT")
OK=$(node -p 'JSON.parse(process.argv[1]).ok' "$RESULT")
{
  echo "# D2 daily 附件：只差大小写的文件名"
  echo
  echo "结果：**$([ "$OK" = true ] && echo 通过 || echo 失败)** · 运行于 $(date -u '+%Y-%m-%d %H:%M:%S') UTC · dovetail $(cd "$ROOT" && git rev-parse --short HEAD) · 临时目录的文件系统$FS"
  echo
  echo "真实的 daily 边车（\`go build ./plugins/alcove/daily/sidecar\`）收 \`hello\` 后收一条 \`onInboxInput\`，带 a/Report.txt 与 b/report.txt，同一输入再发一次。"
  echo
  echo "| 检查 | 结果 |"
  echo "| --- | --- |"
  node -e '
const r = JSON.parse(process.argv[1])
console.log(`| 附件文件夹里的副本 | ${r.files.join("<br>")} |`)
console.log(`| 列给主会话的附件 | ${r.listed.replace(/\|/g, "\\|")} |`)
console.log(`| 两个 255 字节的同名附件（编号后仍不超过 255 字节） | ${r.long.join("<br>")} |`)
' "$RESULT"
} >"$REPORT"
echo "$RESULT"
[ "$OK" = true ]

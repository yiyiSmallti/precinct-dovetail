#!/usr/bin/env bash
# D2 前置：daily 包装进 Alcove 同款的 daily profile（dsh sdk 模板）后能真正启动。
#   打包 daily（引擎随包）→ 新建 sdk 模板 profile → dsh plugin add → --dump-config 检查工具范围
#   → 启动 dsh --profile daily，所有条目都激活（没有 "did not activate"）。
# 用法：e2e/d2-daily-profile.sh   依赖：go、pnpm、node；PATH 里没有 dsh 时装 @deepseek-ai/dsh@0.2.1-rc.5 到临时目录
set -euo pipefail
ROOT=$(cd "$(dirname "$0")/.." && pwd)
W=$(mktemp -d); trap 'rm -rf "$W"' EXIT
step() { printf '\n== %s\n' "$*"; }
fail() { echo "FAIL: $*" >&2; exit 1; }
if ! command -v dsh >/dev/null; then
  step "安装 dsh 0.2.1-rc.5 到临时目录"
  (cd "$W" && npm i --silent --no-audit --no-fund @deepseek-ai/dsh@0.2.1-rc.5 >/dev/null)
  PATH="$W/node_modules/.bin:$PATH"
fi
export DSH_HOME="$W/dsh-home"

step "打包 daily（边车 + 随包引擎 + profile patch）"
"$ROOT/plugins/alcove/daily/build.sh" >/dev/null
(cd "$ROOT" && go build -o "$W/dovetail" ./registry/cli)
"$W/dovetail" pack "$ROOT/plugins/alcove/daily" -o "$W/out" >/dev/null
TGZ=$(ls "$W"/out/precinct-daily-*.tgz)
tar tzf "$TGZ" > "$W/files"
grep -q 'package/node_modules/@precinct/daily-tools/lib/index.js' "$W/files" || fail "engine not bundled"

step "按 Alcove 的做法建 daily profile（sdk 模板）并安装"
dsh --profile daily --from-default-profile sdk --dump-config >/dev/null
dsh plugin --profile daily add "$TGZ" >/dev/null
dsh --profile daily --dump-config > "$W/dump.yml"

step "工具范围：没有文件、shell、MCP、子代理"
python3 - "$W/dump.yml" <<'P'
import re,sys
text=open(sys.argv[1]).read()
entries={}
for block in re.split(r'\n(?=- id: )', text):
    m=re.match(r'- id: (\S+)', block)
    if m: entries[m.group(1)]=block
for id in ['tool-bash','tool-pwsh','tool-jobs','tool-fs','tool-fs-search','mcp-resources','tool-subagent','tool-subagent-fork','tool-subagent-control','tool-workflow','tool-plugin-manager','tool-skill']:
    assert id in entries and '\n  disabled: true' in entries[id], f'{id} is not disabled'
for id in ['router','worker']:
    block=entries[f'dsh-superagent-{id}-preset']
    for bad in ['dsh-tool-bash','dsh-tool-pwsh','dsh-tool-fs','dsh-tool-subagent','dsh-tool-web','dsh-tool-jobs']:
        assert bad not in block, f'{id} preset still has {bad}'
for id in ['dsh-superagent','daily-tools-host','agent-preset-registry','session-controller','workspace','no-uploads']:
    assert id in entries, f'{id} missing'
print('  ok')
P

step "启动 daily 回合进程：所有条目激活"
mkdir -p "$W/bot" && cd "$W/bot"
(sleep 15) | timeout 25 dsh --profile daily >/dev/null 2>"$W/boot.err" || true
grep -i "did not activate" -A12 "$W/boot.err" && fail "entries did not activate"
grep -qi "error" "$W/boot.err" && { cat "$W/boot.err"; fail "errors while booting"; }
echo "  ok"
echo; echo "D2 daily profile: all steps passed"

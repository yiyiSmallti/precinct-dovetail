#!/usr/bin/env bash
# D2 前置：daily 包装进 Alcove 同款的 daily profile（dsh sdk 模板）后能真正启动。
#   打包 daily（引擎随包）→ 新建 sdk 模板 profile → dsh plugin add → --dump-config 检查工具范围
#   → 启动 dsh --profile daily，所有条目都激活（没有 "did not activate"）。
# 用法：e2e/d2-daily-profile.sh   依赖：go、pnpm、node；dsh 用下面钉住的版本，PATH 里不是这一版就装到临时目录
set -euo pipefail
ROOT=$(cd "$(dirname "$0")/.." && pwd)
W=$(mktemp -d); trap 'rm -rf "$W"' EXIT
step() { printf '\n== %s\n' "$*"; }
fail() { echo "FAIL: $*" >&2; exit 1; }
# 必须是这一版：daily 的 engines.dsh 是 ">=0.2.1-rc.5 <0.3.0"，而按 semver，带预发布标签的版本只满足同一
# major.minor.patch 的区间（Alcove internal/plugins/pkg 就是这么判的），所以 0.2.2-rc.1 这类并不在支持范围内，
# 拿它跑出来的结果不作数。跟着 Alcove installer/stage-runtime.sh 随包的 dsh 走。
DSH_PIN=0.2.1-rc.5
HAVE=$(command -v dsh >/dev/null && dsh --version 2>/dev/null || true)
if [ "$HAVE" != "$DSH_PIN" ]; then
  step "安装 dsh $DSH_PIN 到临时目录（PATH 里的是 ${HAVE:-没有}）"
  (cd "$W" && npm i --silent --no-audit --no-fund @deepseek-ai/dsh@"$DSH_PIN" >/dev/null)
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
# patch 要等解析配置时才套用。它引用了模板里不存在的条目时，dsh 只往 stderr 打一行警告就继续，于是该关掉的
# 工具其实没关掉。这正是 dsh 版本漂移的表现（0.2.2-rc.1 删掉了 tool-subagent-list-agents），必须当失败处理。
dsh --profile daily --dump-config > "$W/dump.yml" 2>"$W/dump.err"
grep -i "patch:" "$W/dump.err" && fail "patch did not apply cleanly"

step "工具范围：没有文件、shell、MCP、子代理；主 Session 能联网与用技能，执行器不能"
python3 - "$W/dump.yml" <<'P'
import re,sys
text=open(sys.argv[1]).read()
entries={}
for block in re.split(r'\n(?=- id: )', text):
    m=re.match(r'- id: (\S+)', block)
    if m: entries[m.group(1)]=block
for id in ['tool-bash','tool-pwsh','tool-jobs','tool-fs','tool-fs-search','mcp-resources','tool-subagent','tool-subagent-fork','tool-subagent-control','tool-workflow','tool-plugin-manager','tool-skill']:
    assert id in entries and '\n  disabled: true' in entries[id], f'{id} is not disabled'
# 两个 preset 都碰不到这台机器。主 Session 另有联网与技能（README"挂上联网与技能"：搜索要 DeepSeek 凭据，
# 读公开网页不用），执行器连网也不给——所以 dsh-tool-web 只在执行器那边是禁品，别再把它写进共用的黑名单。
for id in ['router','worker']:
    block=entries[f'dsh-superagent-{id}-preset']
    for bad in ['dsh-tool-bash','dsh-tool-pwsh','dsh-tool-fs','dsh-tool-subagent','dsh-tool-jobs']:
        assert bad not in block, f'{id} preset still has {bad}'
assert 'dsh-tool-web' not in entries['dsh-superagent-worker-preset'], 'worker preset has dsh-tool-web'
for need in ['dsh-tool-web','dsh-tool-skill','dsh-skill-filesystem']:
    assert need in entries['dsh-superagent-router-preset'], f'router preset lost {need}'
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

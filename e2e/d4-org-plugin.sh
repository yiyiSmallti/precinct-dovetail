#!/usr/bin/env bash
# PRD D4（组织）的插件一侧：cloister 插件的核心对真实的 Cloister 服务跑——
#   TestRealCloister      企微扫码加入 → 管理员批准 → 策略快照 → 注册实例 → 本机回合 → 退出组织 → 取回退出时的导出
#   TestRealOrgWorkspace  标记组织工作区、同步与租约、网关令牌、第二台设备只读、会话层合并失败时同步与派发都停、退出与撤销时删除文件夹
#   TestRealLocalTask     云端 bot 请求在本机跑任务：卡片、接受/拒绝/停止、结果回传
#   TestRealInvite        用管理员发的邀请码加入（没开企微扫码登录的组织，Cloister API 1.8.0）→ 批准 → 连上 → 退出
#   TestRealMemberClaim   成员声明（Cloister API 1.12.0，Charter ADR 0012 B7）：写进 policy/member、用策略里的公钥验过、
#                         写明 hello 给的 mesh 身份；第二台设备要同一个 Alcove 的声明被拒；旧版 Alcove 不要；退出时清掉
#   TestRealForge         Gitea 账号绑定（Cloister API 1.16.0）：Gitea 上已有同名账号时设置页说明并给出两条路，点「用我的 Gitea 账号授权」
#                         → 浏览器授权并确认 → 设备自己拿到 OAuth 令牌、真推送成功、账号密码没被动、快到期的令牌先换新、退出后不留
#                         （云用 CLOISTER_E2E_FORGE=1 起；连廊还没有这个模式时记为跳过）
#   TestRealForgeWriteDenied  Gitea 站点只让名单里的账号写（XJR_HUMAN_WRITE_UIDS）：连廊开的账号拿不到令牌时设置页说明原因和找谁、
#                         不给没用的按钮；站点把账号加进名单后设备自己拿到令牌、真推送成功（连廊或假 Gitea 还没有这个名单时记为跳过）
#   TestRealSessions      会话仓库（ADR 0013 S1，API 1.10.0）：旧连廊暂存→升级补传、三轮三段、离线补传、回包丢失、
#                         重启重发待确认段、待确认段丢失按 seq 认下、结束、个人工作区不传、删除时连中断写入的临时段一起清掉。连廊还没有会话仓库时记为跳过
# 云是 precinct-cloister 的 e2e 环境（e2e/serve.ts）：真实的 access、sync、bothost 和假企微，编排器是替身，
# 所以不需要 containerd 也不需要 root。每个测试起一份全新的云（自己的数据库），因为其中有的会退出组织，
# 同一个成员紧接着再加入会撞上还没清完的上一次。
# 用法：DATABASE_URL=postgres://… e2e/d4-org-plugin.sh
#   CLOISTER_DIR（默认 ../precinct-cloister）是检出，要先 `npm install` 过。依赖：go、node >= 22.18、能建库的 Postgres。
# 写出 e2e/report/D4-org-plugin.md。
set -euo pipefail
ROOT=$(cd "$(dirname "$0")/.." && pwd)
CL=$(cd "${CLOISTER_DIR:-$ROOT/../precinct-cloister}" && pwd)
: "${DATABASE_URL:?需要 DATABASE_URL：一个能 CREATE DATABASE 的 Postgres}"
W=$(mktemp -d); CLOUD_PID=
stop_cloud() { if [ -n "$CLOUD_PID" ]; then kill "$CLOUD_PID" 2>/dev/null || true; wait "$CLOUD_PID" 2>/dev/null || true; CLOUD_PID=; fi; }
trap 'stop_cloud; rm -rf "$W"' EXIT
REPORT="$ROOT/e2e/report/D4-org-plugin.md"; mkdir -p "$(dirname "$REPORT")"
ROWS=(); FAILED=0
check() { # check <name> <ok:0|1> <detail>
  local mark="✅"; [ "$2" = 1 ] || { mark="❌"; FAILED=1; }
  ROWS+=("| $1 | $mark | $3 |"); printf '%s %s — %s\n' "$mark" "$1" "$3"
}

run() { # run <test> <what it covers> [NAME=value for serve.ts]
  local t=$1 envf="$W/$1.env" log="$W/$1.log" serve_env=${3:-}
  # shellcheck disable=SC2086
  (cd "$CL" && exec env $serve_env node e2e/serve.ts "$envf" >"$W/$1.cloud.log" 2>&1) & CLOUD_PID=$!
  for _ in $(seq 300); do [ -f "$envf" ] && break; kill -0 "$CLOUD_PID" 2>/dev/null || break; sleep 0.2; done
  if [ ! -f "$envf" ]; then
    check "$2" 0 "云没有起来：$(tail -3 "$W/$1.cloud.log" | tr '\n|' '  ')"; stop_cloud; return
  fi
  local ok=1
  # shellcheck disable=SC1090
  (. "$envf" && cd "$ROOT" && go test -count=1 -timeout 10m -run "^$t\$" -v ./plugins/alcove/cloister/internal/core) >"$log" 2>&1 || ok=0
  # 一个被跳过的测试不算通过：变量没传到就是这个样子。只有会话仓库在连廊版本不够时、成员声明在 Cloister
  # 还没有那个接口时（CI 跟 Cloister main，precinct-cloister#74 合并以前）可以跳过。
  local why=""
  case $t in
    TestRealSessions) why="without the session repository" ;;
    TestRealMemberClaim) why="no member-claim endpoint" ;;
    TestRealForge) why="without Gitea account binding" ;;
    TestRealForgeWriteDenied) why="without Gitea account binding|without a human-write list" ;;
  esac
  if [ -n "$why" ] && grep -q "^--- SKIP: $t " "$log" && grep -qE "$why" "$log"; then
    ROWS+=("| $2 | ⏭️ | $(grep -m1 -E "$why" "$log" | sed 's/^ *//' | tr '|' ' ') |"); echo "⏭️ $2"; stop_cloud; return
  fi
  grep -q "^--- PASS: $t " "$log" || ok=0
  local detail; detail=$(grep -E "^(--- (PASS|FAIL|SKIP): $t |real Cloister)" "$log" | tail -2 | tr '\n|' '  ')
  [ "$ok" = 1 ] || { echo "--- $t"; tail -40 "$log"; echo "--- cloud"; tail -20 "$W/$1.cloud.log"; }
  check "$2" "$ok" "${detail:-没有结果行}"
  stop_cloud
}

echo "== cloister 插件对真实 Cloister（$(cd "$CL" && git rev-parse --short HEAD)）"
run TestRealCloister "加入、批准、策略、实例、本机回合、退出并取回导出"
run TestRealOrgWorkspace "组织工作区：同步与租约、网关令牌、只读设备、会话层合并失败时不同步不派发、退出与撤销时删除"
run TestRealLocalTask "云端 bot 的本机任务：卡片、接受、拒绝、停止、结果回传"
run TestRealInvite "邀请码加入：编的码被拒、手打的码能用、要批准、码不落盘"
run TestRealMemberClaim "成员声明：交给 Alcove、用策略里的公钥验过、绑定 mesh 身份、第二台设备被拒、旧版 Alcove 不要、退出清掉"
run TestRealForge "Gitea 账号绑定：同名账号时给出两条路、浏览器授权确认后设备自己拿到令牌、真推送、密码不动、令牌续期、退出不留" CLOISTER_E2E_FORGE=1
run TestRealForgeWriteDenied "Gitea 写名单：连廊开的账号不让写时设置页说明、加进名单后设备自己拿到令牌并推送成功" CLOISTER_E2E_FORGE=1
run TestRealSessions "会话仓库：旧连廊暂存后补传、三轮三段、离线补传、回包丢失、重启重发、待确认段丢失按 seq 认下、结束、个人不传、删除时清掉中断写入的临时段"

{
  echo "# D4 组织：cloister 插件对真实 Cloister"
  echo
  echo "结果：**$([ $FAILED = 0 ] && echo 通过 || echo 失败)** · 运行于 $(date -u '+%Y-%m-%d %H:%M:%S') UTC · dovetail $(cd "$ROOT" && git rev-parse --short HEAD) · cloister $(cd "$CL" && git rev-parse --short HEAD)"
  echo
  echo "cloister 插件的核心（\`plugins/alcove/cloister/internal/core\`，假 Alcove 宿主与假 daily 边车）对真实的 access、sync、bothost 与假企微；编排器是替身，不跑真实沙盒。每个测试一份全新的云。"
  echo
  echo "| 步骤 | 结果 | 细节 |"
  echo "| --- | --- | --- |"
  printf '%s\n' "${ROWS[@]}"
} >"$REPORT"
echo "report: $REPORT"
[ $FAILED = 0 ] || exit 1
printf '\nD4 org plugin: all checks passed\n'

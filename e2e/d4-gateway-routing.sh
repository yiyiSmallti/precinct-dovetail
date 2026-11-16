#!/usr/bin/env bash
# PRD D4 (platform-core): a local org workspace's model calls go through the org gateway.
#   real dsh runtime + the cloister package added to the workspace profile (cordis.patch.yml = platform-core)
#   → precinct-gateway route (pi-ai, openai-completions) → real Gatehouse (org mode) + gatehouse-cloister
#   → Cloister fake resolves the gateway_token → fake model provider.
# Checks: the turn is answered through Gatehouse with the Cloister user and data class; confidential
# stays on the local target; without the gateway env the route does not exist (no fallback); the
# session log upload is off in the org process.
# Usage: e2e/d4-gateway-routing.sh
#   GATEHOUSE_DIR (default ../precinct-gatehouse) and CLOISTER_DIR (default ../precinct-cloister) are
#   checkouts; the Cloister one needs `npm install` once. DSH_VERSION (default 0.2.1-rc.5) is installed
#   from npm into a temporary directory unless DSH_NODE_MODULES points at one that has @deepseek-ai/dsh.
# Needs: go, node >= 22.18, npm, pnpm (dsh installs plugins with it), python3, curl. Writes e2e/report/D4-gateway-routing.md.
set -euo pipefail
ROOT=$(cd "$(dirname "$0")/.." && pwd)
GH=$(cd "${GATEHOUSE_DIR:-$ROOT/../precinct-gatehouse}" && pwd)
CL=$(cd "${CLOISTER_DIR:-$ROOT/../precinct-cloister}" && pwd)
W=$(mktemp -d); PIDS=()
cleanup() { for p in "${PIDS[@]}"; do kill "$p" 2>/dev/null || true; done; wait 2>/dev/null || true; rm -rf "$W"; }
trap cleanup EXIT
REPORT="$ROOT/e2e/report/D4-gateway-routing.md"; mkdir -p "$(dirname "$REPORT")"
ROWS=(); FAILED=0
check() { # check <name> <ok:0|1> <detail>
  local mark="✅"; [ "$2" = 1 ] || { mark="❌"; FAILED=1; }
  ROWS+=("| $1 | $mark | $3 |"); printf '%s %s — %s\n' "$mark" "$1" "$3"
}
port() { python3 -c 'import socket;s=socket.socket();s.bind(("127.0.0.1",0));print(s.getsockname()[1])'; }
waitfor() { for _ in $(seq 100); do curl -fs "$1" >/dev/null 2>&1 && return 0; sleep 0.1; done; echo "timeout waiting for $1" >&2; return 1; }

echo "== build"
(cd "$GH" && go build -o "$W/gatehouse" ./cmd/gatehouse)
(cd "$ROOT" && go build -o "$W/gatehouse-cloister" ./plugins/gatehouse/cloister/sidecar)
NM=${DSH_NODE_MODULES:-}
if [ -z "$NM" ]; then
  mkdir -p "$W/dsh" && (cd "$W/dsh" && npm init -y >/dev/null && npm i --silent --no-audit --no-fund "@deepseek-ai/dsh@${DSH_VERSION:-0.2.1-rc.5}" >/dev/null)
  NM="$W/dsh/node_modules"
fi
DSH="$NM/@deepseek-ai/dsh/$(node -p "require('$NM/@deepseek-ai/dsh/package.json').bin.dsh")"
(cd "$ROOT/plugins/alcove/cloister" && npm pack --silent --pack-destination "$W" >/dev/null)
PKG=$(ls "$W"/precinct-cloister-*.tgz)

echo "== start the Cloister fake, two fake model providers, Gatehouse (org mode)"
CP=$(port); LP=$(port); XP=$(port); GP=$(port)
(cd "$CL" && PORT=$CP FAKE_GW_SECRET=d4-secret exec node fake/server.ts >"$W/cloister.log" 2>&1) & PIDS+=($!)
cat > "$W/provider.py" <<'P'
import json, sys, time, http.server
name, port, log = sys.argv[1], int(sys.argv[2]), sys.argv[3]
class H(http.server.BaseHTTPRequestHandler):
    protocol_version = 'HTTP/1.1'
    def log_message(self, *a): pass
    def do_POST(self):
        body = json.loads(self.rfile.read(int(self.headers['Content-Length'])))
        open(log, 'a').write(json.dumps({'body': body, 'auth': self.headers.get('Authorization', '')}, ensure_ascii=False) + '\n')
        text = f'[{name}] 收到'
        if body.get('stream'):
            self.send_response(200); self.send_header('Content-Type', 'text/event-stream'); self.send_header('Connection', 'close'); self.end_headers()
            def ev(o): self.wfile.write(b'data: ' + json.dumps(o, ensure_ascii=False).encode() + b'\n\n'); self.wfile.flush()
            base = {'id': 'c1', 'object': 'chat.completion.chunk', 'created': int(time.time()), 'model': body['model']}
            ev({**base, 'choices': [{'index': 0, 'delta': {'role': 'assistant', 'content': text}, 'finish_reason': None}]})
            ev({**base, 'choices': [{'index': 0, 'delta': {}, 'finish_reason': 'stop'}], 'usage': {'prompt_tokens': 10, 'completion_tokens': 5, 'total_tokens': 15}})
            self.wfile.write(b'data: [DONE]\n\n'); self.wfile.flush(); self.close_connection = True
            return
        out = json.dumps({'id': 'c1', 'object': 'chat.completion', 'created': 0, 'model': body['model'],
            'choices': [{'index': 0, 'message': {'role': 'assistant', 'content': text}, 'finish_reason': 'stop'}],
            'usage': {'prompt_tokens': 10, 'completion_tokens': 5, 'total_tokens': 15}}, ensure_ascii=False).encode()
        self.send_response(200); self.send_header('Content-Type', 'application/json'); self.send_header('Content-Length', str(len(out))); self.end_headers(); self.wfile.write(out)
http.server.ThreadingHTTPServer(('127.0.0.1', port), H).serve_forever()
P
touch "$W/local.jsonl" "$W/cloud.jsonl"
python3 "$W/provider.py" local "$LP" "$W/local.jsonl" & PIDS+=($!)
python3 "$W/provider.py" cloud "$XP" "$W/cloud.jsonl" & PIDS+=($!)
waitfor "http://127.0.0.1:$CP/v1/health"
cat > "$W/config.yaml" <<Y
listen: 127.0.0.1:$GP
mode: org
data_dir: $W/gh
providers:
  - { name: local, base_url: "http://127.0.0.1:$LP/v1", target: local, models: [a] }
  - { name: cloud, base_url: "http://127.0.0.1:$XP/v1", target: external, models: [strong] }
default_group: local-general
routing_groups:
  local-general: { type: order, members: [cloud/strong, local/a] }
  local-daily: { type: order, members: [local/a] }
  external-strong: { type: order, members: [cloud/strong] }
plugins:
  - { name: cloister, kind: auth_policy, path: "$W/gatehouse-cloister", args: [--url, "http://127.0.0.1:$CP"] }
  - { name: cloister-audit, kind: audit_sink, path: "$W/gatehouse-cloister", args: [--url, "http://127.0.0.1:$CP"] }
redaction:
  mode_by_target: { local: audit, external: mask }
Y
mkdir -p "$W/gh"
GATEHOUSE_CLOISTER_SECRET=d4-secret "$W/gatehouse" serve --config "$W/config.yaml" >"$W/gatehouse.log" 2>&1 & PIDS+=($!)
waitfor "http://127.0.0.1:$GP/healthz"
mint() { curl -fs -X POST "http://127.0.0.1:$CP/_fake/gateway-tokens" -H 'Content-Type: application/json' -d "$1" | python3 -c 'import json,sys;print(json.load(sys.stdin)["token"])'; }

echo "== org workspace profile: sdk template + the cloister package (what workspace.attach does)"
export DSH_HOME="$W/dsh-home"
node "$DSH" --profile ws --from-default-profile sdk --dump-config >/dev/null
# The output goes to a file; on failure it is what says why (a missing pnpm, which dsh installs plugins with, is exit 127).
node "$DSH" plugin --profile ws add "$PKG" >"$W/plugin-add.log" 2>&1 || { rc=$?; echo "dsh plugin add failed ($rc):" >&2; cat "$W/plugin-add.log" >&2; exit "$rc"; }
INT=$(mint '{"org_user_id":"u_li","data_class":"internal","department":"市场部"}')
CONF=$(mint '{"org_user_id":"u_zhang","data_class":"confidential","department":"研发部"}')
DUMP=$(PRECINCT_GATEWAY_URL="http://127.0.0.1:$GP" PRECINCT_GATEWAY_TOKEN=x node "$DSH" --profile ws --dump-config 2>&1)
check "cloister 包装进工作区 profile，platform-core 层生效" "$(grep -q "precinct-gateway" <<<"$DUMP" && grep -q "@precinct/cloister" <<<"$DUMP" && echo 1 || echo 0)" "\`dsh plugin add\` 之后 \`--dump-config\` 里有 @precinct/cloister 层与 precinct-gateway 路由"

# turn <label> <env...>: one SDK session turn like Alcove's runtime (initialize, session/prompt, session/wait)
cat > "$W/turn.mjs" <<'J'
import { spawn } from 'node:child_process'
import { createInterface } from 'node:readline'
const [dsh, cwd, provider, model, sid] = process.argv.slice(2)
const p = spawn(process.execPath, [dsh, '--profile', 'ws'], { cwd, stdio: ['pipe', 'pipe', 'pipe'] })
let err = ''; p.stderr.on('data', d => { err += d })
const pending = new Map(); let id = 0; const texts = []
createInterface({ input: p.stdout }).on('line', line => {
  let m; try { m = JSON.parse(line) } catch { return }
  if (m.id !== undefined && pending.has(m.id)) { const [ok, ko] = pending.get(m.id); pending.delete(m.id); m.error ? ko(new Error(JSON.stringify(m.error))) : ok(m.result) }
  else if (m.id !== undefined && m.method) p.stdin.write(JSON.stringify({ jsonrpc: '2.0', id: m.id, error: { code: -32601, message: 'not handled' } }) + '\n')
  else if (m.method) { const s = JSON.stringify(m.params ?? {}); if (s.includes('收到')) texts.push(s) }
})
const call = (method, params) => new Promise((ok, ko) => { const i = ++id; pending.set(i, [ok, ko]); p.stdin.write(JSON.stringify({ jsonrpc: '2.0', id: i, method, params }) + '\n') })
const out = { initialized: false, answered: false, error: '' }
const timer = setTimeout(() => { out.error = 'timeout; stderr: ' + err.slice(-800); console.log(JSON.stringify(out)); p.kill('SIGKILL'); process.exit(0) }, 90000)
try {
  await call('initialize', { cwd, provider, model })
  out.initialized = true
  await call('session/prompt', { sessionId: sid, contentBlocks: [{ type: 'text', text: '季度报告草稿' }] })
  await call('session/wait', { sessionId: sid })
  out.answered = texts.length > 0
  // rotate: rewrite the credential file in place, then a second turn in the same process
  if (process.env.ROTATE_FILE) {
    const { writeFileSync, renameSync } = await import('node:fs')
    // like the sidecar: a new file renamed over the old one
    writeFileSync(process.env.ROTATE_FILE + '.tmp', `version: 1\nrefs:\n  PRECINCT_GATEWAY_TOKEN: ${JSON.stringify(process.env.ROTATE_TOKEN)}\n`, { mode: 0o600 })
    renameSync(process.env.ROTATE_FILE + '.tmp', process.env.ROTATE_FILE)
    await new Promise(r => setTimeout(r, 1500))
    texts.length = 0
    await call('session/prompt', { sessionId: sid + '-2', contentBlocks: [{ type: 'text', text: '换新后再问一次' }] })
    await call('session/wait', { sessionId: sid + '-2' })
    out.answeredAfterRotate = texts.length > 0
  }
} catch (e) { out.error = String(e.message ?? e).slice(0, 400) }
clearTimeout(timer)
console.log(JSON.stringify(out))
try { await Promise.race([call('shutdown', null), new Promise(r => setTimeout(r, 3000))]) } catch {}
p.kill(); process.exit(0)
J
mkdir -p "$W/ws"
lines() { wc -l <"$1" | tr -d ' '; }
# The newest audit record once there are more than $1 (default 0): Gatehouse writes it after it has answered, so
# right after a turn it may not be there yet (waits up to 10 s).
lastaudit() { python3 - "$W/gh/audit" "${1:-0}" <<'P'
import glob, json, sys, time
def recs(): return [json.loads(l) for f in sorted(glob.glob(sys.argv[1] + '/*.jsonl')) for l in open(f) if l.strip()]
end = time.time() + 10
while len(recs()) <= int(sys.argv[2]) and time.time() < end: time.sleep(0.2)
r = recs(); r = r[-1] if r else {}; print(r.get('user', '-'), r.get('data_class', '-'), r.get('model', r.get('route_model', '-')))
P
}
auditcount() { cat "$W"/gh/audit/*.jsonl 2>/dev/null | grep -c . || true; }
field() { python3 -c 'import json,sys;print(json.loads(sys.argv[1]).get(sys.argv[2]))' "$1" "$2"; }

echo "== checks"
A=$(auditcount)
R=$(PRECINCT_GATEWAY_URL="http://127.0.0.1:$GP" PRECINCT_GATEWAY_TOKEN="$INT" node "$W/turn.mjs" "$DSH" "$W/ws" precinct-gateway auto s1)
read -r U C M <<<"$(lastaudit "$A")"
AUTH=$(tail -1 "$W/cloud.jsonl" | python3 -c 'import json,sys;print(json.loads(sys.stdin.read() or "{}").get("auth",""))')
check "internal 工作区：回合经 Gatehouse 应答" "$([ "$(field "$R" answered)" = True ] && [ "$(lines "$W/cloud.jsonl")" -ge 1 ] && [ "$U" = u_li ] && echo 1 || echo 0)" "SDK $R；Gatehouse 审计 user=$U data_class=$C；外部提供方收到 $(lines "$W/cloud.jsonl") 次"
check "上游拿不到设备令牌" "$(! grep -q "$INT" <<<"$AUTH" && echo 1 || echo 0)" "上游请求 Authorization 不是 gateway_token（由 Gatehouse 换成提供方凭据）"

N=$(lines "$W/cloud.jsonl")
A=$(auditcount)
R=$(PRECINCT_GATEWAY_URL="http://127.0.0.1:$GP/v1" PRECINCT_GATEWAY_TOKEN="$CONF" node "$W/turn.mjs" "$DSH" "$W/ws" precinct-gateway auto s2)
read -r U C M <<<"$(lastaudit "$A")"
check "confidential 工作区：只走本地目标" "$([ "$(field "$R" answered)" = True ] && [ "$(lines "$W/cloud.jsonl")" = "$N" ] && [ "$(lines "$W/local.jsonl")" -ge 1 ] && [ "$C" = confidential ] && echo 1 || echo 0)" "SDK $R；data_class=$C；外部新增 $(( $(lines "$W/cloud.jsonl") - N )) 次，本地 $(lines "$W/local.jsonl") 次（网关地址带 /v1 也可）"

TOTAL=$(( $(lines "$W/cloud.jsonl") + $(lines "$W/local.jsonl") ))
R=$(PRECINCT_GATEWAY_URL="http://127.0.0.1:$GP" PRECINCT_GATEWAY_TOKEN="gwt_not_issued" node "$W/turn.mjs" "$DSH" "$W/ws" precinct-gateway auto s3)
check "无效 gateway_token：回合失败，不改走别处" "$([ "$(field "$R" answered)" = False ] && [ $(( $(lines "$W/cloud.jsonl") + $(lines "$W/local.jsonl") )) = "$TOTAL" ] && echo 1 || echo 0)" "SDK $R；模型提供方没有新请求"

# the sidecar's per-workspace credential file wins over the launch env and reloads while dsh runs
CRED="$W/cred.yaml"; printf 'version: 1\nrefs:\n  PRECINCT_GATEWAY_TOKEN: "gwt_expired"\n' >"$CRED"; chmod 600 "$CRED"
R=$(PRECINCT_GATEWAY_URL="http://127.0.0.1:$GP" PRECINCT_GATEWAY_TOKEN="gwt_also_expired" PRECINCT_CREDENTIALS_FILE="$CRED" ROTATE_FILE="$CRED" ROTATE_TOKEN="$INT" node "$W/turn.mjs" "$DSH" "$W/ws" precinct-gateway auto rot)
check "运行中换新网关令牌：凭据文件改写后同一进程恢复" "$([ "$(field "$R" answered)" = False ] && [ "$(field "$R" answeredAfterRotate)" = True ] && echo 1 || echo 0)" "启动环境和凭据文件里都是过期令牌时回合失败；边车改写凭据文件后，不重启 dsh 的下一回合经 Gatehouse 应答：SDK $R"

R=$(node "$W/turn.mjs" "$DSH" "$W/ws" precinct-gateway auto s4)
check "没有网关环境：precinct-gateway 路由不存在" "$([ "$(field "$R" answered)" = False ] && echo 1 || echo 0)" "SDK $R"

SL=$(PRECINCT_GATEWAY_URL="http://127.0.0.1:$GP" PRECINCT_GATEWAY_TOKEN=x node "$DSH" --profile ws --dump-config 2>&1 | grep -A2 "id: session-log-deepseek" | grep -c "disabled" || true)
check "组织进程关闭会话日志上传" "$([ "$SL" -ge 1 ] && echo 1 || echo 0)" "session-log-deepseek 在有网关环境时 disabled"

{
  echo "# D4 本机组织工作区经组织网关（platform-core）"
  echo
  echo "结果：**$([ $FAILED = 0 ] && echo 通过 || echo 失败)** · 运行于 $(date -u '+%Y-%m-%d %H:%M:%S') UTC · dsh $(node -p "require('$NM/@deepseek-ai/dsh/package.json').version") · gatehouse $(cd "$GH" && git rev-parse --short HEAD) · cloister $(cd "$CL" && git rev-parse --short HEAD)"
  echo
  echo "真实 dsh 运行时（sdk 模板 + \`dsh plugin add\` 装入 @precinct/cloister，即 Alcove 的 workspace.attach）按 Alcove 的方式起 SDK 会话（initialize 选 precinct-gateway/auto），模型调用经 pi-ai openai-completions 路由到真实 Gatehouse（org 模式 + gatehouse-cloister），令牌由 Cloister 假端点解析。"
  echo
  echo "| 步骤 | 结果 | 细节 |"
  echo "| --- | --- | --- |"
  printf '%s\n' "${ROWS[@]}"
} >"$REPORT"
echo "report: $REPORT"
[ $FAILED = 0 ] || { echo "--- gatehouse.log"; tail -20 "$W/gatehouse.log"; echo "--- plugin-add.log"; tail -5 "$W/plugin-add.log"; exit 1; }
printf '\nD4 gateway routing: all checks passed\n'

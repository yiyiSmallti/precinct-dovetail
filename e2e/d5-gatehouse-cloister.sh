#!/usr/bin/env bash
# PRD D5: gatehouse-cloister between a real Gatehouse (org mode) and the Cloister fake.
#   - department and data class from Cloister take effect in Gatehouse
#   - Cloister's policy endpoint down -> Gatehouse answers 503
#   - Gatehouse audit records reach Cloister as origin "gateway" records
# Usage: e2e/d5-gatehouse-cloister.sh
#   GATEHOUSE_DIR (default ../precinct-gatehouse) and CLOISTER_DIR (default ../precinct-cloister)
#   are checkouts of those repositories; the Cloister one needs `npm install` once.
# Needs: go, node >= 22.18, python3, curl. Writes e2e/report/D5-gatehouse-cloister.md.
set -euo pipefail
ROOT=$(cd "$(dirname "$0")/.." && pwd)
GH=$(cd "${GATEHOUSE_DIR:-$ROOT/../precinct-gatehouse}" && pwd)
CL=$(cd "${CLOISTER_DIR:-$ROOT/../precinct-cloister}" && pwd)
W=$(mktemp -d); PIDS=()
cleanup() { for p in "${PIDS[@]}"; do kill "$p" 2>/dev/null || true; done; wait 2>/dev/null || true; rm -rf "$W"; }
trap cleanup EXIT
REPORT="$ROOT/e2e/report/D5-gatehouse-cloister.md"; mkdir -p "$(dirname "$REPORT")"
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

echo "== start the Cloister fake, two fake model providers"
CP=$(port); LP=$(port); XP=$(port); GP=$(port)
(cd "$CL" && PORT=$CP FAKE_GW_SECRET=d5-secret exec node fake/server.ts >"$W/cloister.log" 2>&1) & PIDS+=($!); CL_PID=$!
cat > "$W/provider.py" <<'P'
import json, sys, http.server
name, port, log = sys.argv[1], int(sys.argv[2]), sys.argv[3]
class H(http.server.BaseHTTPRequestHandler):
    def log_message(self, *a): pass
    def do_POST(self):
        body = json.loads(self.rfile.read(int(self.headers['Content-Length'])))
        open(log, 'a').write(json.dumps(body, ensure_ascii=False) + '\n')
        text = body['messages'][-1].get('content', '')
        out = json.dumps({'id': 'c1', 'object': 'chat.completion', 'created': 0, 'model': body['model'],
            'choices': [{'index': 0, 'message': {'role': 'assistant', 'content': f'[{name}] {text}'}, 'finish_reason': 'stop'}],
            'usage': {'prompt_tokens': 10, 'completion_tokens': 5, 'total_tokens': 15}}).encode()
        self.send_response(200); self.send_header('Content-Type', 'application/json'); self.send_header('Content-Length', str(len(out))); self.end_headers(); self.wfile.write(out)
http.server.ThreadingHTTPServer(('127.0.0.1', port), H).serve_forever()
P
python3 "$W/provider.py" local "$LP" "$W/local.jsonl" & PIDS+=($!)
python3 "$W/provider.py" cloud "$XP" "$W/cloud.jsonl" & PIDS+=($!)
touch "$W/local.jsonl" "$W/cloud.jsonl"
waitfor "http://127.0.0.1:$CP/v1/health"

echo "== start Gatehouse in org mode with gatehouse-cloister"
# group names follow the fake's policy snapshot (allowed_groups: local-daily, local-general, external-strong)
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
GATEHOUSE_CLOISTER_SECRET=d5-secret "$W/gatehouse" serve --config "$W/config.yaml" >"$W/gatehouse.log" 2>&1 & PIDS+=($!)
waitfor "http://127.0.0.1:$GP/healthz"

mint() { curl -fs -X POST "http://127.0.0.1:$CP/_fake/gateway-tokens" -H 'Content-Type: application/json' -d "$1" | python3 -c 'import json,sys;print(json.load(sys.stdin)["token"])'; }
chat() { # chat <token> <model> <text> -> writes $W/resp.json, prints "status model"
  curl -s -o "$W/resp.json" -D "$W/resp.h" -w '%{http_code}' "http://127.0.0.1:$GP/v1/chat/completions" \
    -H "Authorization: Bearer $1" -H 'Content-Type: application/json' \
    -d "{\"model\":\"$2\",\"messages\":[{\"role\":\"user\",\"content\":\"$3\"}]}"
  printf ' %s' "$(grep -i '^x-gatehouse-model:' "$W/resp.h" | tr -d '\r' | cut -d' ' -f2)"
}
code() { python3 -c 'import json,sys;print(json.load(open(sys.argv[1])).get("error",{}).get("code",""))' "$W/resp.json"; }
lines() { wc -l <"$1" | tr -d ' '; }
lastaudit() { python3 - "$W/gh/audit" <<'P'
import glob, json, sys
recs = [json.loads(l) for f in sorted(glob.glob(sys.argv[1] + '/*.jsonl')) for l in open(f)]
r = recs[-1]; print(r.get('tenant', ''), r.get('user', ''), r.get('department', ''), r.get('data_class', ''), r.get('policy_version', ''))
P
}

echo "== checks"
DEPT=$(curl -fs "http://127.0.0.1:$CP/_fake/state" >/dev/null && mint '{"org_user_id":"u_li"}' >/dev/null; curl -fs "http://127.0.0.1:$CP/_fake/state" | python3 -c 'import json,sys;print([u["department"] for u in json.load(sys.stdin)["users"] if u["org_user_id"]=="u_li"][0])')
INT=$(mint '{"org_user_id":"u_li","data_class":"internal"}')
CONF=$(mint '{"org_user_id":"u_zhang","data_class":"confidential"}')

read -r S M <<<"$(chat "$INT" auto 'hello')"
read -r T U D C V <<<"$(lastaudit)"
check "internal 令牌 → 外部强模型可用" "$([ "$S" = 200 ] && [ "$M" = cloud/strong ] && echo 1 || echo 0)" "status=$S model=$M"
check "部门与租户来自 Cloister" "$([ "$T" = org_fake ] && [ "$U" = u_li ] && [ "$D" = "$DEPT" ] && [ -n "$D" ] && echo 1 || echo 0)" "Gatehouse 审计：tenant=$T user=$U department=$D policy_version=$V（Cloister 里该用户部门=$DEPT）"

N=$(lines "$W/cloud.jsonl")
read -r S M <<<"$(chat "$CONF" auto 'confidential plan')"
read -r T U D C V <<<"$(lastaudit)"
check "confidential 令牌 → 只走本地" "$([ "$S" = 200 ] && [ "$M" = local/a ] && [ "$(lines "$W/cloud.jsonl")" = "$N" ] && [ "$C" = confidential ] && echo 1 || echo 0)" "status=$S model=$M data_class=$C，外部模型新增请求 $(( $(lines "$W/cloud.jsonl") - N )) 次"

read -r S M <<<"$(chat "$CONF" external-strong 'confidential to external')"
check "confidential 指定外部组 → 拒绝" "$([ "$S" = 403 ] && [ "$(lines "$W/cloud.jsonl")" = "$N" ] && echo 1 || echo 0)" "status=$S code=$(code)"

read -r S M <<<"$(chat not-a-token auto 'hi')"
check "无效令牌 → 401" "$([ "$S" = 401 ] && echo 1 || echo 0)" "status=$S code=$(code)"

read -r S M <<<"$(chat "$INT" forbidden-model 'hi')"
check "Cloister 越权（forbidden-model）→ 403" "$([ "$S" = 403 ] && echo 1 || echo 0)" "status=$S code=$(code)"

# audit records arrive at Cloister through the AuditSink
for _ in $(seq 50); do
  CNT=$(curl -fs "http://127.0.0.1:$CP/_fake/audit" | python3 -c 'import json,sys;print(sum(1 for r in json.load(sys.stdin) if r["origin"]=="gateway"))')
  [ "$CNT" -ge 5 ] && break; sleep 0.2
done
AUD=$(curl -fs "http://127.0.0.1:$CP/_fake/audit" | python3 -c '
import json,sys
rs=[r for r in json.load(sys.stdin) if r["origin"]=="gateway"]
conf=[r for r in rs if r.get("data_class")=="confidential" and r["result"]=="ok"]
c=conf[0] if conf else {}
print(len(rs), c.get("actor",""), c.get("gateway",{}).get("target",""), c.get("gateway",{}).get("redaction_mode",""), sorted({r["result"] for r in rs}))')
read -r CNT ACT TGT RM RES <<<"$AUD"
check "审计记录送达 Cloister（origin gateway）" "$([ "$CNT" -ge 5 ] && [ "$ACT" = u_zhang ] && [ "$TGT" = local ] && echo 1 || echo 0)" "Cloister 收到 $CNT 条；confidential 那条 actor=$ACT target=$TGT redaction_mode=$RM；result 种类 $RES"

# policy endpoint down -> 503 (fresh token: Gatehouse caches resolved contexts for at most org.policy_cache)
FRESH=$(mint '{"org_user_id":"u_wang"}')
kill "$CL_PID"; wait "$CL_PID" 2>/dev/null || true
read -r S M <<<"$(chat "$FRESH" auto 'policy down')"
check "策略端点宕机 → Gatehouse 503" "$([ "$S" = 503 ] && [ "$(code)" = policy_unavailable ] && echo 1 || echo 0)" "status=$S code=$(code)"

{
  echo "# D5 gatehouse-cloister"
  echo
  echo "结果：**$([ $FAILED = 0 ] && echo 通过 || echo 失败)** · 运行于 $(date -u '+%Y-%m-%d %H:%M:%S') UTC · gatehouse $(cd "$GH" && git rev-parse --short HEAD) · cloister $(cd "$CL" && git rev-parse --short HEAD)"
  echo
  echo "真实 Gatehouse（\`mode: org\`）+ \`gatehouse-cloister\`（AuthPolicy + AuditSink，同一可执行文件）+ Cloister 假端点（\`precinct-cloister/fake\`）。两个假模型提供方：\`local\`（本地目标）与 \`cloud\`（外部目标）。路由组名取自假端点策略快照的 \`allowed_groups\`。"
  echo
  echo "| 步骤 | 结果 | 细节 |"
  echo "| --- | --- | --- |"
  printf '%s\n' "${ROWS[@]}"
} >"$REPORT"
echo "report: $REPORT"
[ $FAILED = 0 ] || { echo "--- gatehouse.log"; tail -20 "$W/gatehouse.log"; exit 1; }
printf '\nD5: all checks passed\n'

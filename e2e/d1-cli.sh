#!/usr/bin/env bash
# PRD D1 的 CLI 部分：打包签名五个包 → 发布到本地静态目录 → 经 HTTP 校验 → 镜像 → 篡改一个包 → 校验被拒。
# dovetail 插件在 Alcove 里浏览、安装、更新的部分见 precinct-alcove 的 e2e/market_test.go。
# 用法：e2e/d1-cli.sh   依赖：go、pnpm、python3（起静态 HTTP 服务）
# 写出 e2e/report/D1-cli.md。
set -euo pipefail
ROOT=$(cd "$(dirname "$0")/.." && pwd)
HTTP_PID=; W=$(mktemp -d)
REPORT="$ROOT/e2e/report/D1-cli.md"; mkdir -p "$(dirname "$REPORT")"
# 报告：每进入下一步就把上一步记成通过；中途退出时当前这一步记成失败，报告照样写出来，
# 这样红的那次也有工件说明停在哪里。没走到的步骤不列。
ROWS=(); CURRENT=""; DETAIL=""
close() { if [ -n "$CURRENT" ]; then ROWS+=("| $CURRENT | $1 | $DETAIL |"); CURRENT=""; DETAIL=""; fi; }
step() { close "✅"; CURRENT="$1"; printf '\n== %s\n' "$1"; }
detail() { DETAIL="$1"; }
fail() { echo "FAIL: $*" >&2; exit 1; }
report() {
  local rc=$1
  {
    echo "# D1 市场 CLI"
    echo
    echo "结果：**$([ "$rc" = 0 ] && echo 通过 || echo 失败)** · 运行于 $(date -u '+%Y-%m-%d %H:%M:%S') UTC · dovetail $(cd "$ROOT" && git rev-parse --short HEAD)"
    echo
    echo "PRD D1 的 CLI 部分：真实地打包签名五个第一方包，发布到静态目录，经本地 HTTP 校验，镜像到组织目录并由组织密钥续签，再篡改包与索引确认校验会拒。dovetail 插件在 Alcove 里浏览、安装、更新的部分见 precinct-alcove 的 \`e2e/market_test.go\`。"
    echo
    echo "| 步骤 | 结果 | 细节 |"
    echo "| --- | --- | --- |"
    printf '%s\n' "${ROWS[@]}"
  } >"$REPORT"
  echo "report: $REPORT"
}
trap 'rc=$?; close "$([ $rc = 0 ] && echo "✅" || echo "❌")"; report "$rc"; kill $HTTP_PID 2>/dev/null || true; rm -rf "$W"' EXIT
DAILY=$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["version"])' "$ROOT/plugins/alcove/daily/package.json")
# 跟着包的版本走：写死版本号的话，插件一升版这一步就在找不存在的文件，脚本会在这里挂掉。
CLOISTER=$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["version"])' "$ROOT/plugins/alcove/cloister/package.json")
DT="$W/dovetail"; (cd "$ROOT" && go build -o "$DT" ./registry/cli)
"$ROOT/plugins/gatehouse/cloister/build.sh"   # the gatehouse plugin ships Go executables in bin/
"$ROOT/plugins/alcove/daily/build.sh"          # the daily plugin ships its sidecar in bin/
"$ROOT/plugins/alcove/dovetail/build.sh"       # so do the market
"$ROOT/plugins/alcove/cloister/build.sh"       # and the org plugin

step "生成第一方与组织两把密钥"
"$DT" keygen "$W/first-party" >/dev/null; "$DT" keygen "$W/org" >/dev/null

step "pack：检查 package.json、pnpm pack、检查 tarball"
for d in bundles/daily-tools plugins/alcove/dovetail plugins/alcove/daily plugins/alcove/cloister plugins/gatehouse/cloister; do
  "$DT" pack "$ROOT/$d" -o "$W/out"
done
detail "五个第一方包：daily-tools、dovetail、daily、cloister、gatehouse-cloister"

step "pack 拒绝带 prepare 脚本的包"
mkdir -p "$W/bad" && cat > "$W/bad/package.json" <<'J'
{ "name": "bad", "version": "1.0.0", "engines": { "dsh": "*" }, "dsh": { "bundle": { "patch": "./p.yml" } }, "scripts": { "prepare": "echo hi" } }
J
"$DT" pack "$W/bad" -o "$W/out" 2>"$W/bad.err" && fail "bad package packed"; grep -q prepare "$W/bad.err"

step "签名格式：.sig 是一行 base64（64 字节 Ed25519 签名，签 .tgz 的 32 字节 sha256 摘要），与 Alcove internal/plugins/sig 一致"
"$DT" sign "$W/out/precinct-daily-$DAILY.tgz" -key "$W/first-party.key" >/dev/null
SIGCHK=$(python3 - "$W/out/precinct-daily-$DAILY.tgz" "$W/first-party.pub" <<'P'
import base64,hashlib,sys
sig=base64.b64decode(open(sys.argv[1]+'.sig').read().strip()); pub=base64.b64decode(open(sys.argv[2]).read().strip())
assert len(sig)==64 and len(pub)==32, (len(sig),len(pub))
try:
    from cryptography.hazmat.primitives.asymmetric.ed25519 import Ed25519PublicKey
    Ed25519PublicKey.from_public_bytes(pub).verify(sig, hashlib.sha256(open(sys.argv[1],'rb').read()).digest()); print("independent ed25519 check: ok")
except ImportError: print("cryptography not installed; length check only")
P
)
echo "  $SIGCHK"
detail "64 字节签名 + 32 字节公钥；$SIGCHK"

step "pack 拒绝 git/本地路径依赖"
mkdir -p "$W/bad2" && cat > "$W/bad2/package.json" <<'J'
{ "name": "bad2", "version": "1.0.0", "engines": { "dsh": "*" }, "dsh": { "bundle": { "patch": "./p.yml" } }, "dependencies": { "remote": "owner/repository" } }
J
"$DT" pack "$W/bad2" -o "$W/out" 2>"$W/bad2.err" && fail "git dependency packed"; grep -q "only registry" "$W/bad2.err"

step "keygen 不覆盖已有密钥文件"
"$DT" keygen "$W/first-party" >/dev/null 2>&1 && fail "keygen overwrote an existing key"

step "sign + publish 到静态目录"
"$DT" sign "$W"/out/*.tgz -key "$W/first-party.key" >/dev/null
"$DT" publish "$W"/out/*.tgz -dir "$W/site" -key "$W/first-party.key"
test "$(python3 -c "import json;print(len(json.load(open('$W/site/index.json'))['plugins']))")" = 5 || fail "index should list 5 plugins"
detail "index.json 列出 5 个插件，由第一方密钥签名"

step "同一版本不同内容不得重复发布"
# COPYFILE_DISABLE: macOS BSD tar would add AppleDouble ("._package") entries, which pkgfile refuses; GNU tar ignores it.
cd "$W" && mkdir -p repack && tar xzf out/precinct-daily-$DAILY.tgz -C repack && echo "changed" >> repack/package/README.md && COPYFILE_DISABLE=1 tar czf changed.tgz -C repack package && cd - >/dev/null
"$DT" publish "$W/changed.tgz" -dir "$W/site" -key "$W/first-party.key" 2>"$W/dup.err" && fail "republished different bytes"; grep -q "already published" "$W/dup.err"

step "版本号倒退不得发布：新版本必须高于已发布的版本"
mkdir -p "$W/older" && cat > "$W/older/package.json" <<J
{ "name": "@precinct/daily", "version": "0.0.1", "files": ["p.yml"], "engines": { "dsh": "*" }, "dsh": { "bundle": { "patch": "./p.yml" } } }
J
echo '[]' > "$W/older/p.yml"
"$DT" pack "$W/older" -o "$W/out4" >/dev/null
"$DT" publish "$W/out4/precinct-daily-0.0.1.tgz" -dir "$W/site" -key "$W/first-party.key" 2>"$W/older.err" && fail "published an older version"; grep -q "not newer" "$W/older.err"

step "不同包名展平成同一文件名时拒绝发布"
mkdir -p "$W/flat" && cat > "$W/flat/package.json" <<J
{ "name": "precinct-daily", "version": "$DAILY", "files": ["p.yml"], "engines": { "dsh": "*" }, "dsh": { "bundle": { "patch": "./p.yml" } } }
J
echo '[]' > "$W/flat/p.yml"
"$DT" pack "$W/flat" -o "$W/out3" >/dev/null
"$DT" publish "$W/out3/precinct-daily-$DAILY.tgz" -dir "$W/site" -key "$W/first-party.key" 2>"$W/flat.err" && fail "filename collision published"; grep -q "already uses" "$W/flat.err"

step "经 HTTP 校验索引与全部包"
PORT=$(python3 -c 'import socket;s=socket.socket();s.bind(("127.0.0.1",0));print(s.getsockname()[1])')
(cd "$W/site" && exec python3 -m http.server "$PORT" --bind 127.0.0.1 >/dev/null 2>&1) & HTTP_PID=$!
for _ in $(seq 50); do curl -sf "http://127.0.0.1:$PORT/index.json" >/dev/null && break; sleep 0.1; done
"$DT" verify "http://127.0.0.1:$PORT/index.json" -pub "$W/first-party.pub"
detail "索引与五个包经 HTTP 全部校验通过"

step "不信任的公钥：校验被拒"
"$DT" verify "$W/site" -pub "$W/org.pub" >/dev/null 2>&1 && fail "verified with untrusted key"

step "mirror 到组织内网目录并校验"
"$DT" mirror "http://127.0.0.1:$PORT/" "$W/mirror" -pub "$W/first-party.pub" >/dev/null
"$DT" verify "$W/mirror" -pub "$W/first-party.pub" >/dev/null
cmp "$W/site/index.json" "$W/mirror/index.json" || fail "mirror changed the signed index"

step "组织在镜像里追加自己签名的定制包，索引改由组织密钥签"
mkdir -p "$W/custom" && cat > "$W/custom/package.json" <<'J'
{ "name": "@acme/custom", "version": "1.0.0", "files": ["p.yml"], "engines": { "dsh": ">=0.2.1-rc.5 <0.3.0" }, "dsh": { "bundle": { "patch": "./p.yml" } } }
J
echo '[]' > "$W/custom/p.yml"
"$DT" pack "$W/custom" -o "$W/out2" >/dev/null && "$DT" sign "$W/out2/acme-custom-1.0.0.tgz" -key "$W/org.key" >/dev/null
"$DT" publish "$W/out2/acme-custom-1.0.0.tgz" -dir "$W/mirror" -key "$W/org.key" >/dev/null
"$DT" verify "$W/mirror" -pub "$W/first-party.pub" -pub "$W/org.pub" >/dev/null
"$DT" verify "$W/mirror" -pub "$W/first-party.pub" >/dev/null 2>&1 && fail "org-signed index verified without org key"

step "篡改一个包的字节：校验被拒"
python3 - "$W/site/packages/precinct-cloister-$CLOISTER.tgz" <<'P'
import sys; p=sys.argv[1]; b=bytearray(open(p,'rb').read()); b[len(b)//2]^=0xff; open(p,'wb').write(b)
P
"$DT" verify "http://127.0.0.1:$PORT/" -pub "$W/first-party.pub" >"$W/tamper.out" 2>&1 && fail "tampered package verified"
grep -q "FAIL @precinct/cloister" "$W/tamper.out" || fail "tamper not attributed to the right package"
detail "verify 指出 FAIL @precinct/cloister，单独校验那个 .tgz 也被拒"
"$DT" verify "$W/site/packages/precinct-cloister-$CLOISTER.tgz" -pub "$W/first-party.pub" >/dev/null 2>&1 && fail "tampered tgz verified"

step "篡改索引：签名校验被拒"
python3 - "$W/mirror/index.json" <<'P'
import json,sys; p=sys.argv[1]; ix=json.load(open(p)); ix['plugins'][0]['versions'][0]['size']+=1; json.dump(ix,open(p,'w'))
P
"$DT" verify "$W/mirror" -pub "$W/first-party.pub" -pub "$W/org.pub" >/dev/null 2>&1 && fail "tampered index verified"
detail "改一个 size 字段后签名校验不过"

printf '\nD1 CLI: all steps passed\n'

package core

// 已修复的反例（原来在 lease_invariant_cex_test.go，需要 invariants_cex 标签）。
//
// CL-3（原 CEX-CL-1）：acquire 的 HTTP 响应晚于后续的 lease.changed 到达时，
// acquire() 曾无条件写回旧 token，本机在别处持有租约期间变成“可写”。
// 修法：OrgWS 记住已处理过的最大 lease generation（leaseFresh），更旧的
// acquire 响应和事件一律丢弃。TLA+ 模型：invariants/proofs/dovetail-plugins/lease/
// LeaseView.tla，LeaseViewFixed.cfg（FIX=TRUE）下 LocalSingleWriter 成立。
// 见 invariants/dovetail-plugins.md CL-3、CL-6。

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yiyiSmallti/precinct-dovetail/plugins/alcove/cloister/internal/cloister"
)

func TestInvariantCexStaleAcquireResponse(t *testing.T) {
	arrived, release := make(chan struct{}), make(chan struct{})
	c, _ := newInvCore(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/acquire") {
			close(arrived)
			<-release // Cloister issued generation 1 to this device; the answer is slow to arrive.
			writeJSON(w, 200, map[string]any{"resource": "workspace:" + invCloud, "lease_token": "lt-1", "generation": 1,
				"holder": map[string]string{"kind": "device", "id": invDev}, "state": "held", "ttl_s": 900})
			return
		}
		apiErr(w, 404, "not_found", false)
	}))
	me, other := cloister.Holder{Kind: "device", ID: invDev}, cloister.Holder{Kind: "device", ID: "dev_b"}
	done := make(chan error, 1)
	go func() { _, err := c.acquire(context.Background(), invWS); done <- err }()
	<-arrived
	// The event stream, in Cloister's order: generation 1 (this device, with
	// its token), then the user takes the workspace over on device B (generation 2).
	c.leaseChanged(leaseEv(1, me, "lt-1"))
	c.leaseChanged(leaseEv(2, other, ""))
	if tok := c.invToken(); tok != "" {
		t.Fatalf("precondition: after B took the lease the token should be gone, got %q", tok)
	}
	close(release)
	// The answer is stale (B holds a newer generation): "read-only" is the
	// right thing for acquire to say; any other error is not.
	if err := <-done; err != nil && !errors.Is(err, errReadOnly) {
		t.Fatalf("acquire: %v", err)
	}
	time.Sleep(50 * time.Millisecond)
	// Every message has been handled; the last word from Cloister is "B holds generation 2".
	tok := c.invToken()
	env, _ := c.LaunchHook(context.Background(), invWS)
	if tok != "" || env[EnvReadOnly] != "1" {
		t.Fatalf("单写者被破坏：B 持有第 2 代租约，本机仍保留第 1 代 token %q，LaunchHook 可写=%v（PRECINCT_READ_ONLY=%q）",
			tok, env[EnvReadOnly] == "", env[EnvReadOnly])
	}
}

// CL-6（原 CEX-CL-2，已修复：authToken 在 save 失败时记下 grantUnsaved，
// 落盘成功之前不交出新的 org_token）。
// 原反例：README 写明 refresh token“每次轮换，先落盘再用”。
// authToken 在 save() 失败时已经把新 org_token / refresh token 写进内存
// （applyGrant 在 save 之前），第一次调用报错，第二次调用直接返回这个
// org_token 供使用；磁盘上仍是已被 Cloister 作废的旧 refresh token。
// 边车此后重启 → 旧 refresh token 换不到 → 401 → wipe（清除全部组织数据）。
func TestInvariantCexRefreshTokenUsedBeforePersisted(t *testing.T) {
	var current = "rt-1"
	srv := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/access/refresh" {
			apiErr(w, 404, "not_found", false)
			return
		}
		var body struct {
			RefreshToken string `json:"refresh_token"`
		}
		jsonDecode(r, &body)
		if body.RefreshToken != current {
			apiErr(w, 401, "unauthorized", false)
			return
		}
		current = "rt-2" // rotated
		writeJSON(w, 200, map[string]any{"org_id": "org_t", "org_user_id": "u1", "device_id": invDev, "device_state": "approved",
			"refresh_token": "rt-2", "org_token": "org-2", "expires_at": time.Now().Add(15 * time.Minute).UTC().Format(time.RFC3339)})
	})
	c, h := newInvCore(t, srv)
	c.mu.Lock()
	c.token = ""                     // needs a refresh
	if err := c.save(); err != nil { // disk: rt-1
		c.mu.Unlock()
		t.Fatal(err)
	}
	c.mu.Unlock()
	// The next state write fails (disk full, permissions…): stand-in, a directory where the temp file goes.
	tmp := filepath.Join(c.cfg.DataDir, StateFile+".tmp")
	if err := os.Mkdir(tmp, 0o700); err != nil {
		t.Fatal(err)
	}
	_, err1 := c.authToken(context.Background())
	tok2, err2 := c.authToken(context.Background())
	disk, _ := os.ReadFile(filepath.Join(c.cfg.DataDir, StateFile))
	os.Remove(tmp)
	// What a restart reads.
	c2, err := New(c.cfg, h)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c2.Close)
	_, err3 := c2.authToken(context.Background())
	c2.mu.Lock()
	wiped := c2.st.DeviceState == ""
	c2.mu.Unlock()
	if err1 != nil && err2 == nil && tok2 != "" {
		t.Fatalf("org_token %q 在新 refresh token 落盘前就被交出使用（第一次 save 错误：%v）；磁盘上的 refresh token 仍是 rt-1：%v；"+
			"重启后 authToken=%v，组织数据被清除=%v", tok2, err1, strings.Contains(string(disk), `"rt-1"`), err3, wiped)
	}
}

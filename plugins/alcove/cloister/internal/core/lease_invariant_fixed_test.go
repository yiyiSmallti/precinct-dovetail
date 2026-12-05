package core

// 已修复的反例（原来在 lease_invariant_cex_test.go，需要 invariants_cex 标签）。
//
// CL-3（原 CEX-CL-1）：acquire 的 HTTP 响应晚于后续的 lease.changed 到达时，
// acquire() 曾无条件写回旧 token，本机在别处持有租约期间变成“可写”。
// 修法：OrgWS 记住已处理过的最大 lease generation（leaseFresh），更旧的
// acquire 响应和事件一律丢弃。TLA+ 模型：invariants/proofs/dovetail-plugins/lease/
// LeaseView.tla，LeaseViewFixed.cfg（FIX=TRUE）下 LocalSingleWriter 成立。
// 见 invariants/dovetail-plugins.md CL-3。

import (
	"context"
	"errors"
	"net/http"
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

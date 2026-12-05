package core

// 不变量 CL-1（租约本地视图，仅事件流）：只经 lease.changed 按序处理时，
// 本机“可写”（LeaseToken 非空）当且仅当最后一条 held/released 事件说的是
// “本设备持有并带 token”。随机事件序列对真实 leaseChanged 验证。
// 见 invariants/dovetail-plugins.md CL-1、CL-2。

import (
	"math/rand"
	"net/http"
	"testing"

	"github.com/yiyiSmallti/precinct-dovetail/plugins/alcove/cloister/internal/cloister"
)

func TestInvariantLeaseViewFollowsLastEvent(t *testing.T) {
	c, _ := newInvCore(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Pulls that a returning lease starts fail; they do not touch the lease.
		apiErr(w, 404, "not_found", false)
	}))
	me := cloister.Holder{Kind: "device", ID: invDev}
	holders := []cloister.Holder{me, {Kind: "device", ID: "dev_b"}, {Kind: "task", ID: "task_1"}}
	rng := rand.New(rand.NewSource(1))
	for i := 0; i < 400; i++ {
		h := holders[rng.Intn(len(holders))]
		st := []string{"held", "held", "held", "released"}[rng.Intn(4)]
		tok := ""
		if h == me && st == "held" && rng.Intn(4) != 0 {
			tok = "lt-" + string(rune('a'+rng.Intn(26)))
		}
		l := &cloister.Lease{Resource: "workspace:" + invCloud, State: st, Generation: i + 1, Holder: h, LeaseToken: tok}
		before := c.invToken()
		c.leaseChanged(l)
		got := c.invToken()
		var want string
		switch {
		case st == "held" && h == me && tok != "":
			want = tok
		case st == "held":
			want = ""
		case h == me:
			want = ""
		default:
			want = before
		}
		if got != want {
			t.Fatalf("step %d event %+v: token %q, want %q", i, l, got, want)
		}
		// CL-2: a lease held elsewhere never leaves this device writable.
		if st == "held" && h != me && got != "" {
			t.Fatalf("step %d: held by %v yet this device keeps token %q", i, h, got)
		}
	}
}

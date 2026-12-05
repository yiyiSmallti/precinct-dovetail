package core

// 不变量 CL-5（org.notify 队列，notify.go post）：
//  a. 同一条目 id 至多排一份，且是最近一次 post 的内容；
//  b. 非 clear 条目不超过 maxNotices（200），超出先丢最旧的；
//  c. clear 永不被丢弃，相对次序不变；
//  d. 队列里的 Seq 严格递增（flushNotices 依赖 Seq 判断队首是否被替换）。
// daily 未连接（ErrNoLink），flush 不会出队，只检查 post 本身。

import (
	"fmt"
	"math/rand"
	"net/http"
	"testing"

	alcove "github.com/yiyiSmallti/precinct-dovetail/sdk/alcove-plugin-go"
)

func TestInvariantNoticeQueue(t *testing.T) {
	c, _ := newInvCore(t, http.NotFoundHandler())
	c.mu.Lock()
	c.st.Notices = []Notice{{Seq: 1, Clear: true}, {Seq: 2, Item: alcove.InboxItem{ID: "wipe-1", Kind: "message", Text: "w"}}, {Seq: 3, Clear: true}}
	c.st.NoticeSeq = 3
	c.mu.Unlock()
	rng := rand.New(rand.NewSource(7))
	last := map[string]string{"wipe-1": "w"}
	for i := 0; i < 3000; i++ {
		id := fmt.Sprintf("org-%d", rng.Intn(320))
		text := fmt.Sprintf("v%d", i)
		c.post(alcove.InboxItem{ID: id, Kind: "message", Text: text})
		last[id] = text
		c.mu.Lock()
		q := append([]Notice(nil), c.st.Notices...)
		c.mu.Unlock()
		seen, items, clears := map[string]bool{}, 0, 0
		var prev int64
		for _, n := range q {
			if n.Seq <= prev {
				t.Fatalf("op %d: Seq not increasing: %d after %d", i, n.Seq, prev)
			}
			prev = n.Seq
			if n.Clear {
				clears++
				continue
			}
			items++
			if seen[n.Item.ID] {
				t.Fatalf("op %d: id %s queued twice", i, n.Item.ID)
			}
			seen[n.Item.ID] = true
			if n.Item.Text != last[n.Item.ID] {
				t.Fatalf("op %d: id %s queued with %q, last posted %q", i, n.Item.ID, n.Item.Text, last[n.Item.ID])
			}
		}
		if clears != 2 {
			t.Fatalf("op %d: a clear was dropped (%d left)", i, clears)
		}
		if items+clears > maxNotices && items > 0 {
			t.Fatalf("op %d: %d items + %d clears over the cap %d", i, items, clears, maxNotices)
		}
		if !seen[id] {
			t.Fatalf("op %d: the item just posted (%s) is not queued", i, id)
		}
	}
}

package host

// 不变量 DY-3（对话输入“信箱”，host.go Input）：Alcove 会以同一 id 重发
// 输入直到应答。对任意 id 序列与任意的落盘失败：
//  a. 返回 nil（Alcove 收到应答）的 id，积压里恰有一条 Trigger "chat-<id>"，
//     且已落盘（重启后仍在）；
//  b. 从未返回 nil 的 id 不在积压里；
//  c. 积压顺序 = 各 id 第一次成功的顺序。

import (
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestInvariantInputOncePerID(t *testing.T) {
	h := newTestHost(t, func(Item) error { return nil })
	blocker := filepath.Join(h.cfg.BotDir, StateFile+".tmp")
	rng := rand.New(rand.NewSource(3))
	var order []string
	ok := map[string]bool{}
	for i := 0; i < 500; i++ {
		if rng.Intn(5) == 0 {
			os.Mkdir(blocker, 0o700) // saves fail
		} else {
			os.Remove(blocker)
		}
		id := fmt.Sprintf("in-%d", rng.Intn(60))
		if err := h.Input(id, "hi", time.Now()); err == nil && !ok[id] {
			ok[id] = true
			order = append(order, id)
		}
	}
	os.Remove(blocker)
	st, err := loadState(h.cfg.BotDir)
	if err != nil {
		t.Fatal(err)
	}
	h.mu.Lock()
	mem := append([]Trigger(nil), h.st.Backlog...)
	h.mu.Unlock()
	for name, backlog := range map[string][]Trigger{"memory": mem, "disk": st.Backlog} {
		if len(backlog) != len(order) {
			t.Fatalf("%s: backlog has %d triggers, %d inputs were acknowledged", name, len(backlog), len(order))
		}
		for i, tr := range backlog {
			if tr.ID != "chat-"+order[i] {
				t.Fatalf("%s: backlog[%d] = %s, want chat-%s", name, i, tr.ID, order[i])
			}
		}
	}
}

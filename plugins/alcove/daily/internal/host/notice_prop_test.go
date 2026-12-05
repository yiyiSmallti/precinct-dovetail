package host

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"sync"
	"testing"
	"time"

	"pgregory.net/rapid"
)

// [N18 33c9a4d] A fired reminder is kept until the conversation view took
// it: whatever the pattern of failed inbox.posts, each notice is shown
// exactly once in the end, and a failure does not hold up the others.
func TestProp_NoticesKeptUntilShown(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		n := rapid.IntRange(1, 6).Draw(t, "notices")
		fails := rapid.SliceOfN(rapid.IntRange(0, 3), n, n).Draw(t, "failuresBeforeShown")
		var mu sync.Mutex
		calls, shown := map[string]int{}, map[string]int{}
		failFor := map[string]int{}
		for i, f := range fails {
			failFor[fmt.Sprintf("n%d", i)] = f
		}
		post := func(_ context.Context, it Item) error {
			mu.Lock()
			defer mu.Unlock()
			calls[it.ID]++
			if calls[it.ID] <= failFor[it.ID] {
				return errors.New("view unavailable")
			}
			shown[it.ID]++
			return nil
		}
		h := newPropHostPost(t, post)
		defer h.Close()
		h.mu.Lock()
		for i := 0; i < n; i++ {
			h.st.Notices = append(h.st.Notices, notice{ID: fmt.Sprintf("n%d", i), Text: "⏰", TS: time.Now()})
		}
		h.mu.Unlock()
		h.Start()
		// Failures are retried on a later step: keep stepping until the
		// queue is empty.
		deadline := time.Now().Add(5 * time.Second)
		for {
			h.mu.Lock()
			left := len(h.st.Notices)
			h.mu.Unlock()
			if left == 0 || time.Now().After(deadline) {
				break
			}
			h.poke()
			time.Sleep(2 * time.Millisecond)
		}
		mu.Lock()
		defer mu.Unlock()
		for id, f := range failFor {
			if shown[id] != 1 {
				t.Fatalf("%s (fails %d times) shown %d times; calls %v", id, f, shown[id], calls)
			}
		}
	})
}

// newPropHostPost is newPropHost with its own conversation view.
func newPropHostPost(t *rapid.T, post func(context.Context, Item) error) *Host {
	return newPropHostWith(t, func(c *Config) { c.Post = post })
}

// newPropHostWith is newPropHost with cfg adjusted by set.
func newPropHostWith(t *rapid.T, set func(*Config)) *Host {
	dir, err := os.MkdirTemp("", "hostprop")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	cfg := Config{BotDir: dir, Listener: ln, Endpoint: ln.Addr().String(),
		Launch: func(context.Context, map[string]string) error { return errors.New("no engine in this test") },
		Post:   func(context.Context, Item) error { return nil }}
	set(&cfg)
	h, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

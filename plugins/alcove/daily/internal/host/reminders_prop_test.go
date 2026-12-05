package host

// Property tests generalising fixed bugs; see docs/property-tests.md (fix ids in brackets).

import (
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"sync"
	"testing"
	"time"

	"pgregory.net/rapid"
)

// [N15 c29014f, reminders.go] A reminder put off from its card comes back on
// the Feishu chat the reminder itself was for (or the bound chat when
// reminders are mirrored), whether or not its card's notice is still queued:
// a notice leaves the queue once it is shown, which is usually long before
// the person clicks "later".
func TestProp_SnoozeKeepsReminderChat(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		h := newPropHost(t)
		defer h.Close()
		n := rapid.IntRange(1, 4).Draw(t, "reminders")
		chats := make([]string, n)
		shown := make([]bool, n)
		for i := range chats {
			chats[i] = rapid.SampledFrom([]string{"", "oc_asked", "oc_other"}).Draw(t, "chat")
			shown[i] = rapid.Bool().Draw(t, "shown")
		}
		mirror := rapid.Bool().Draw(t, "mirror")
		h.mu.Lock()
		if mirror {
			h.st.Lark.On, h.st.Lark.Mirror, h.st.Lark.Owner, h.st.Lark.Chat = true, true, "ou_me", "oc_bound"
		}
		now := time.Now()
		for i, chat := range chats {
			h.remindLocked(fmt.Sprintf("r%d", i), "喝水", "", chat, now)
		}
		for i := range chats {
			if !shown[i] {
				continue
			}
			for j := range h.st.Notices {
				if h.st.Notices[j].ID == fmt.Sprintf("r%d", i) {
					h.st.Notices = append(h.st.Notices[:j], h.st.Notices[j+1:]...)
					break
				}
			}
		}
		h.mu.Unlock()
		for i, chat := range chats {
			h.mu.Lock()
			before := len(h.st.Snoozes)
			h.mu.Unlock()
			if err := h.Action(fmt.Sprintf("r%d", i), "snooze:10m"); err != nil {
				t.Fatalf("snooze r%d: %v", i, err)
			}
			h.mu.Lock()
			if len(h.st.Snoozes) != before+1 {
				h.mu.Unlock()
				t.Fatalf("snooze r%d: %d snoozes, want %d", i, len(h.st.Snoozes), before+1)
			}
			got := h.st.Snoozes[before].LarkChat
			h.mu.Unlock()
			want := chat
			if want == "" && mirror {
				want = "oc_bound"
			}
			if got != want {
				t.Fatalf("snooze of r%d (asked in %q, shown %v, mirror %v) goes to %q, want %q", i, chat, shown[i], mirror, got, want)
			}
		}
	})
}

// [N14 cbcb7cd, engine.go] The reminders page lists the schedules still to
// come: after schedules fire in any order, the last view the page was sent
// lists exactly the schedules that are left, not one that already fired.
func TestProp_FiredScheduleLeavesPage(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		var mu sync.Mutex
		var last *View
		h := newPropHostWith(t, func(c *Config) {
			c.Changed = func(v View) { mu.Lock(); last = &v; mu.Unlock() }
		})
		defer h.Close()
		n := rapid.IntRange(1, 4).Draw(t, "schedules")
		now := time.Now()
		h.mu.Lock()
		for i := 0; i < n; i++ {
			id := fmt.Sprintf("s%d", i)
			h.st.Schedules[id] = Schedule{ID: id, At: now.Add(time.Duration(i+1) * time.Minute).UTC().Format(time.RFC3339), Timezone: "UTC",
				Action: ScheduleAction{Kind: "notify", Text: "喝水"}, CreatedBy: json.RawMessage(`{"source":"engine","id":"prop"}`)}
		}
		h.changedLocked()
		h.mu.Unlock()
		fire := rapid.SliceOfNDistinct(rapid.IntRange(0, n-1), 1, n, rapid.ID[int]).Draw(t, "fire")
		left := map[string]bool{}
		for i := 0; i < n; i++ {
			left[fmt.Sprintf("s%d", i)] = true
		}
		listed := func() []string {
			mu.Lock()
			defer mu.Unlock()
			if last == nil {
				return nil
			}
			var ids []string
			for _, s := range last.Schedules {
				ids = append(ids, s.ID)
			}
			sort.Strings(ids)
			return ids
		}
		for _, i := range fire {
			id := fmt.Sprintf("s%d", i)
			h.mu.Lock()
			sc := h.st.Schedules[id]
			at, _ := time.Parse(time.RFC3339, sc.At)
			h.fireLocked(sc, at, time.Now())
			h.mu.Unlock()
			delete(left, id)
			var want []string
			for id := range left {
				want = append(want, id)
			}
			sort.Strings(want)
			deadline := time.Now().Add(2 * time.Second)
			for !reflect.DeepEqual(listed(), want) && time.Now().Before(deadline) {
				time.Sleep(10 * time.Millisecond)
			}
			if got := listed(); !reflect.DeepEqual(got, want) {
				t.Fatalf("after %s fired the page lists %v, want %v", id, got, want)
			}
		}
	})
}

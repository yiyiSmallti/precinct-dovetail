package host

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"testing"
	"time"

	"pgregory.net/rapid"
)

// [N15 c29014f] A task whose turn ends before the host has recorded its
// session (the end arrives while task.start is still being answered) still
// gets its report to the engine, whenever the end arrives.
func TestProp_EarlyTaskEndIsReported(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		f := &fakeTaskAlcove{started: make(chan struct{}, 1), answer: make(chan struct{}), delivered: map[string]int{}}
		early := rapid.Bool().Draw(t, "endBeforeStartAnswered")
		errText := rapid.SampledFrom([]string{"", "", "crashed"}).Draw(t, "turnError")
		h := newPropHostWith(t, func(c *Config) { c.StartTask, c.PromptTask, c.CancelTask = f.start, f.prompt, f.cancel })
		defer h.Close()
		defer f.answered.Do(func() { close(f.answer) })
		if _, err := h.launch(json.RawMessage(`{"taskId":"T","ticketId":"K","prompt":"do it"}`)); err != nil {
			t.Fatal(err)
		}
		<-f.started
		if early {
			h.SessionIdle("s-T", "all done", errText)
		}
		f.answered.Do(func() { close(f.answer) })
		want := "T:r1"
		if errText != "" {
			want = "T:failed"
		}
		for deadline := time.Now().Add(3 * time.Second); ; time.Sleep(time.Millisecond) {
			h.mu.Lock()
			st := h.st.Tasks["T"].State
			h.mu.Unlock()
			if st != "asking" {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("task never started")
			}
		}
		if !early {
			h.SessionIdle("s-T", "all done", errText)
		}
		h.mu.Lock()
		defer h.mu.Unlock()
		var ids []string
		for _, u := range h.st.TaskEvents {
			ids = append(ids, fmt.Sprint(u.Event["id"]))
		}
		found := false
		for _, id := range ids {
			found = found || id == want
		}
		if !found {
			t.Fatalf("task events %v, want %s among them (state %s)", ids, want, h.st.Tasks["T"].State)
		}
	})
}

// [N15 c29014f] The settings page's view is handed over one delivery at a
// time and the last one handed over is the latest view, however slow each
// delivery is: an older snapshot never lands after a newer one.
func TestProp_PageUpdatesEndAtLatestView(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		n := rapid.IntRange(2, 8).Draw(t, "changes")
		delays := rapid.SliceOfN(rapid.IntRange(0, 4), 1, 64).Draw(t, "deliveryDelaysMs")
		var mu sync.Mutex
		calls, inFlight, overlapped := 0, 0, false
		last := -1
		changed := func(v View) {
			mu.Lock()
			d := time.Duration(delays[calls%len(delays)]) * time.Millisecond
			calls++
			inFlight++
			overlapped = overlapped || inFlight > 1
			mu.Unlock()
			time.Sleep(d)
			mu.Lock()
			inFlight--
			last = len(v.Schedules)
			mu.Unlock()
		}
		h := newPropHostWith(t, func(c *Config) { c.Changed = changed })
		defer h.Close()
		s := &session{h: h, attached: true}
		at := time.Now().UTC().Add(72 * time.Hour)
		for i := 0; i < n; i++ {
			raw, _ := json.Marshal(map[string]any{"schedule": Schedule{ID: fmt.Sprintf("s%d", i), At: at.Format(time.RFC3339Nano), Timezone: "UTC"}})
			if _, err := s.Request(context.Background(), "schedule.set", raw); err != nil {
				t.Fatal(err)
			}
		}
		// Wait for the deliveries to settle.
		for deadline := time.Now().Add(3 * time.Second); ; time.Sleep(5 * time.Millisecond) {
			mu.Lock()
			idle := inFlight == 0 && calls > 0
			mu.Unlock()
			h.mu.Lock()
			idle = idle && !h.changing && h.latest == nil
			h.mu.Unlock()
			if idle {
				time.Sleep(10 * time.Millisecond)
				mu.Lock()
				idle = inFlight == 0
				mu.Unlock()
			}
			if idle || time.Now().After(deadline) {
				break
			}
		}
		mu.Lock()
		defer mu.Unlock()
		if overlapped {
			t.Fatalf("deliveries overlapped")
		}
		if last != n {
			t.Fatalf("last view handed over has %d schedules, latest has %d", last, n)
		}
	})
}

package host

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"
)

// A dependent sub-Ticket continues in the worktree of its predecessor's
// latest task Alcove started, never of an attempt it declined (ADR 0008).
func TestLaunchReusesStartedPredecessorTask(t *testing.T) {
	h := newTestHost(t, func(Item) error { return nil })
	h.cfg.StartTask = func(ctx context.Context, _ TaskRequest) (TaskStart, error) {
		<-ctx.Done()
		return TaskStart{}, ctx.Err()
	}
	at := time.Now()
	h.mu.Lock()
	h.st.Tasks["tk_a-1"] = &localTask{ID: "tk_a-1", TicketID: "tk_a", State: "stopped", Workspace: "ws_old", At: at}
	h.st.Tasks["tk_a-2"] = &localTask{ID: "tk_a-2", TicketID: "tk_a", State: "idle", Workspace: "ws_a", At: at.Add(time.Minute)}
	h.st.Tasks["tk_a-3"] = &localTask{ID: "tk_a-3", TicketID: "tk_a", State: "declined", At: at.Add(2 * time.Minute)}
	h.mu.Unlock()
	for i := range 10 {
		id := fmt.Sprintf("tk_b-%d", i)
		raw, _ := json.Marshal(map[string]any{"taskId": id, "ticketId": "tk_b", "prompt": "写前端", "origin": "daily",
			"worktree": map[string]any{"name": "wt-feat", "reuse": "tk_a"}})
		if _, err := h.launch(raw); err != nil {
			t.Fatal(err)
		}
		h.mu.Lock()
		got := h.st.Tasks[id].ReuseOf
		h.mu.Unlock()
		if got != "tk_a-2" {
			t.Fatalf("reuseOf %q, want the latest started task tk_a-2", got)
		}
	}
}

package host

import (
	"context"
	"encoding/json"
	"fmt"
	"sync/atomic"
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

// A follow-up gets a new assignment ID for reports, but Alcove gets one
// task.start and exactly one session.prompt per supplemental message.
func TestFollowupsKeepOneAlcoveSession(t *testing.T) {
	h := newTestHost(t, func(Item) error { return nil })
	var starts atomic.Int32
	h.cfg.StartTask = func(_ context.Context, r TaskRequest) (TaskStart, error) {
		starts.Add(1)
		return TaskStart{Accepted: true, Workspace: "ws", Session: "sid-" + r.ID}, nil
	}
	var prompts []string
	h.cfg.PromptTask = func(_ context.Context, ws, sid, text string) error {
		if ws != "ws" || sid != "sid-a" {
			t.Fatalf("wrong session %s %s", ws, sid)
		}
		prompts = append(prompts, text)
		return nil
	}
	launch := func(id, prev string) {
		t.Helper()
		req, _ := json.Marshal(map[string]any{"taskId": id, "ticketId": "ticket", "prompt": "original", "resumeOf": prev, "worktree": map[string]string{"name": "wt"}})
		res, err := h.launch(req)
		if err != nil || res.(map[string]bool)["accepted"] != true {
			t.Fatal(res, err)
		}
	}
	launch("a", "")
	if err := waitUntil(func() bool { h.mu.Lock(); defer h.mu.Unlock(); return h.st.Tasks["a"].State == "running" }); err != nil {
		t.Fatal(err)
	}
	h.SessionIdle("sid-a", "first done", "")
	prev := "a"
	for _, id := range []string{"b", "c"} {
		launch(id, prev)
		launch(id, prev)
		// The saved binding survives a restart between resume and input.
		st, err := loadState(h.cfg.BotDir)
		if err != nil {
			t.Fatal(err)
		}
		h.mu.Lock()
		h.st = st
		h.mu.Unlock()
		old, _ := json.Marshal(map[string]string{"taskId": prev, "text": "obsolete", "inputId": "old"})
		if res, err := h.input(t.Context(), old); err != nil || res.(map[string]bool)["delivered"] {
			t.Fatal(res, err)
		}
		msg, _ := json.Marshal(map[string]string{"taskId": id, "text": "follow-up " + id, "inputId": "input-" + id})
		for range 2 {
			if res, err := h.input(t.Context(), msg); err != nil || !res.(map[string]bool)["delivered"] {
				t.Fatal(res, err)
			}
		}
		if _, err := h.stop(t.Context(), old); err != nil {
			t.Fatal(err)
		}
		h.SessionIdle("sid-a", "done "+id, "")
		if got := h.st.TaskEvents[len(h.st.TaskEvents)-1]; got.TaskID != id || got.Event["text"] != "done "+id {
			t.Fatal(got)
		}
		if h.st.Tasks[id].grantID() != "a" || h.treeStartedLocked("child", "ticket") != "a" {
			t.Fatal("lost original grant")
		}
		prev = id
	}
	if starts.Load() != 1 || len(h.st.Notices) != 1 || fmt.Sprint(prompts) != "[follow-up b follow-up c]" {
		t.Fatal(starts.Load(), len(h.st.Notices), prompts)
	}
}

func TestFollowupRefusesUnrelatedOrBusySession(t *testing.T) {
	h := newTestHost(t, func(Item) error { return nil })
	h.cfg.PromptTask = func(context.Context, string, string, string) error { t.Fatal("unexpected prompt"); return nil }
	for _, change := range []func(*localTask){
		func(a *localTask) { a.TicketID = "sibling" },
		func(a *localTask) { a.Worktree = "other" },
		func(a *localTask) { a.Executor = "other" },
		func(a *localTask) { a.State = "running" },
		func(a *localTask) { a.State = "stopped" },
		func(a *localTask) { a.Session = "" },
		func(a *localTask) { a.Cancelling = true },
	} {
		old := &localTask{ID: "a", TicketID: "t", Session: "s", Workspace: "ws", Origin: "daily", State: "idle"}
		change(old)
		h.st.Tasks["a"] = old
		res, err := h.launch([]byte(`{"taskId":"b","ticketId":"t","resumeOf":"a","prompt":"hello"}`))
		if err != nil || res.(map[string]any)["accepted"] != false || h.st.Tasks["b"] != nil {
			t.Fatal(res, err)
		}
	}
}

func TestDispatchSiblingsShareWorkspaceAndReviewRoute(t *testing.T) {
	h := newTestHost(t, func(Item) error { return nil })
	h.cfg.BotID = "code"
	requests := make(chan TaskRequest, 4)
	release := make(chan struct{})
	h.cfg.StartTask = func(ctx context.Context, r TaskRequest) (TaskStart, error) {
		requests <- r
		if r.ID == "a" {
			select {
			case <-release:
			case <-ctx.Done():
				return TaskStart{}, ctx.Err()
			}
		}
		return TaskStart{Accepted: true, Session: "session-" + r.ID, Workspace: "work"}, nil
	}
	h.st.CardTriggers["card-abc"] = "abc"
	h.panelTickets = map[string]string{"t-a": "root", "t-b": "root", "t-c": "root"}
	for _, id := range []string{"a", "b", "c"} {
		h.st.Tasks[id] = &localTask{ID: id, TicketID: "t-" + id, Card: "abc", State: "asking", Origin: "daily"}
	}
	go h.ask("a")
	select {
	case <-requests:
	case <-time.After(3 * time.Second):
		t.Fatal("no start")
	}
	go h.ask("b")
	if err := waitUntil(func() bool { h.mu.Lock(); defer h.mu.Unlock(); return h.treeWaiting["b"] }); err != nil {
		t.Fatal(err)
	}
	close(release)
	for _, id := range []string{"b", "c"} {
		// c's launch was recorded earlier but its goroutine only got scheduled now.
		if id == "c" {
			go h.ask("c")
		}
		select {
		case r := <-requests:
			if r.ID != id || r.ReuseOf != "a" && r.ReuseOf != "b" || r.Bot != "code" || r.ReviewCard != "abc" || r.CardID != "" {
				t.Fatalf("bad sibling route: %+v", r)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("sibling stayed blocked")
		}
	}
	if err := waitUntil(func() bool { h.mu.Lock(); defer h.mu.Unlock(); return len(h.asking) == 0 }); err != nil {
		t.Fatal(err)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.turnEndedLocked(&localTask{ID: "non-card", TicketID: "standalone"}, "检查完毕\n问用户：要跑哪组测试？", "")
	ev := h.st.TaskEvents[len(h.st.TaskEvents)-1].Event
	if ev["final"] != false || ev["question"] != "要跑哪组测试？" {
		t.Fatal(ev)
	}
}

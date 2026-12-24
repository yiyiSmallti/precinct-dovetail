package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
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
		if err != nil || res.(map[string]any)["accepted"] != true {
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

// interruptedHost has task "a" of ticket "t" cut off by a restart.
func interruptedHost(t *testing.T) (*Host, chan string) {
	t.Helper()
	h := newTestHost(t, func(Item) error { return nil })
	calls := make(chan string, 16)
	h.cfg.StartTask = func(_ context.Context, r TaskRequest) (TaskStart, error) {
		calls <- "start " + r.ID + " reuse " + r.ReuseOf
		return TaskStart{Accepted: true, Workspace: "ws", Session: "sid-" + r.ID}, nil
	}
	h.cfg.PromptTask = func(_ context.Context, ws, sid, text string) error {
		if !strings.Contains(text, "接着做") || !strings.Contains(text, "original") {
			t.Errorf("prompt %q", text)
		}
		calls <- "prompt " + ws + " " + sid
		return nil
	}
	h.cfg.CancelTask = func(_ context.Context, ws, sid string) error {
		calls <- "cancel " + ws + " " + sid
		return nil
	}
	h.mu.Lock()
	h.st.Tasks["a"] = &localTask{ID: "a", TicketID: "t", Title: "预测", Prompt: "original", Origin: "daily", State: "running", Workspace: "ws", Session: "sid-a", Worktree: "wt", At: time.Now()}
	h.mu.Unlock()
	return h, calls
}

func retryTask(t *testing.T, h *Host, id, prev, executor string) {
	t.Helper()
	raw, _ := json.Marshal(map[string]any{"taskId": id, "ticketId": "t", "prompt": "original", "retryOf": prev, "executor": executor, "worktree": map[string]string{"name": "wt"}})
	res, err := h.launch(raw)
	if err != nil || res.(map[string]any)["accepted"] != true || res.(map[string]any)["awaits"] != "start" {
		t.Fatal(res, err)
	}
}

func waitState(t *testing.T, h *Host, id, state string) {
	t.Helper()
	if err := waitUntil(func() bool { h.mu.Lock(); defer h.mu.Unlock(); return h.st.Tasks[id].State == state }); err != nil {
		t.Fatalf("task %s: %+v", id, h.st.Tasks[id])
	}
}

func wantCall(t *testing.T, calls chan string, want string) {
	t.Helper()
	select {
	case got := <-calls:
		if got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("no %q", want)
	}
}

// A retry of a task a restart cut off goes on in its session, again after a
// second restart, and reports under the new assignment.
func TestRetryAfterRestartKeepsSession(t *testing.T) {
	h, calls := interruptedHost(t)
	prev := "a"
	for _, id := range []string{"b", "c"} {
		h.resumeTasks()
		wantCall(t, calls, "cancel ws sid-a")
		retryTask(t, h, id, prev, "")
		wantCall(t, calls, "prompt ws sid-a")
		waitState(t, h, id, "running")
		// The engine's stop of the replaced assignment leaves the session alone.
		if _, err := h.stop(t.Context(), []byte(`{"taskId":"`+prev+`"}`)); err != nil {
			t.Fatal(err)
		}
		prev = id
	}
	h.SessionIdle("sid-a", "done", "")
	h.mu.Lock()
	defer h.mu.Unlock()
	if ev := h.st.TaskEvents[len(h.st.TaskEvents)-1]; ev.TaskID != "c" || ev.Event["text"] != "done" {
		t.Fatal(ev)
	}
	if len(calls) != 0 || h.st.Tasks["c"].grantID() != "a" {
		t.Fatal(len(calls), h.st.Tasks["c"])
	}
}

// A cancel of the cut-off turn still due goes before the prompt, and only once.
func TestRetryCancelsCutOffTurnFirst(t *testing.T) {
	h, calls := interruptedHost(t)
	old := h.st.Tasks["a"]
	old.State, old.Cancelling, old.Interrupted = "failed", true, true
	retryTask(t, h, "b", "a", "")
	wantCall(t, calls, "cancel ws sid-a")
	wantCall(t, calls, "prompt ws sid-a")
	waitState(t, h, "b", "running")
	h.cancelLeft("a")
	if len(calls) != 0 {
		t.Fatal(<-calls)
	}
}

// Another executor, or a task that failed by itself, gets a new session.
func TestRetryStartsNewSession(t *testing.T) {
	for name, change := range map[string]func(*localTask) string{
		"executor": func(*localTask) string { return "codex" },
		"failed":   func(a *localTask) string { a.Interrupted = false; return "" },
	} {
		t.Run(name, func(t *testing.T) {
			h, calls := interruptedHost(t)
			old := h.st.Tasks["a"]
			old.State, old.Interrupted = "failed", true
			retryTask(t, h, "b", "a", change(old))
			wantCall(t, calls, "start b reuse a")
			waitState(t, h, "b", "running")
		})
	}
}

// A session that cannot be continued is said so, never silently replaced;
// the retry after that starts a new one.
func TestRetryOfLostSession(t *testing.T) {
	h, calls := interruptedHost(t)
	old := h.st.Tasks["a"]
	old.State, old.Interrupted = "failed", true
	h.cfg.PromptTask = func(context.Context, string, string, string) error { return errors.New("任务已删除") }
	retryTask(t, h, "b", "a", "")
	waitState(t, h, "b", "failed")
	h.mu.Lock()
	reason := fmt.Sprint(h.st.TaskEvents[len(h.st.TaskEvents)-1].Event["reason"])
	h.mu.Unlock()
	if !strings.Contains(reason, "任务已删除") || !strings.Contains(reason, "新开") || len(calls) != 0 {
		t.Fatal(reason, len(calls))
	}
	retryTask(t, h, "c", "b", "")
	wantCall(t, calls, "start c reuse a")
	waitState(t, h, "c", "running")
}

// Stopped while the prompt is under way: the session does not go on unseen.
func TestStopWhileContinuing(t *testing.T) {
	h, calls := interruptedHost(t)
	old := h.st.Tasks["a"]
	old.State, old.Interrupted = "failed", true
	h.cfg.PromptTask = func(ctx context.Context, _, _, _ string) error {
		calls <- "prompt"
		<-ctx.Done()
		return ctx.Err()
	}
	retryTask(t, h, "b", "a", "")
	wantCall(t, calls, "prompt")
	if _, err := h.stop(t.Context(), []byte(`{"taskId":"b"}`)); err != nil {
		t.Fatal(err)
	}
	wantCall(t, calls, "cancel ws sid-a")
}

func TestPanelContinueStoppedTurn(t *testing.T) {
	h, calls := interruptedHost(t)
	h.cfg.FixedPersona = true
	h.fixedPersona = "只核对这次交付的材料"
	prompt := h.cfg.PromptTask
	h.cfg.PromptTask = func(ctx context.Context, ws, sid, text string) error {
		if !strings.Contains(text, h.fixedPersona) || strings.Contains(text, "助手（Index）") || strings.Contains(text, "Alcove 重启") {
			t.Errorf("incorrect resumed instructions: %s", text)
		}
		return prompt(ctx, ws, sid, text)
	}
	h.SessionIdle("sid-a", "", "你停下了这一轮")
	h.mu.Lock()
	if !h.st.Tasks["a"].Interrupted {
		t.Fatal("stop was not resumable")
	}
	h.st.Tasks["a"].Interrupted = false // existing task from a previous version
	h.st.Tasks["earlier"] = &localTask{ID: "earlier", TicketID: "t", Workspace: "unrelated", State: "failed"}
	h.mu.Unlock()
	var ticket TicketChanged
	if err := json.Unmarshal([]byte(`{"id":"t","state":"waiting","attempts":[{"id":"earlier","state":"ended"},{"id":"a","state":"running","report":{"state":"failed","summary":"你停下了这一轮"}}]}`), &ticket); err != nil {
		t.Fatal(err)
	}
	row := h.panelOf(ticket)
	if row.WorkspaceID != "ws" || len(row.Actions) != 2 || row.Actions[0].Label != "继续" || row.Actions[1].ID != "cancel" || len(row.Actions[0].ID) > 32 {
		t.Fatal(row)
	}
	h.mu.Lock()
	h.recordPanelRowLocked(row, time.Now())
	h.mu.Unlock()
	if _, ok := h.retryChange("t", retryButton("earlier")); ok {
		t.Fatal("stale retry accepted")
	}
	if change, ok := h.retryChange("t", row.Actions[0].ID); !ok || change["kind"] != "retry" || change["assignmentId"] != "a" {
		t.Fatal(change)
	}
	retryTask(t, h, "b", "a", "")
	wantCall(t, calls, "prompt ws sid-a")
	waitState(t, h, "b", "running")
	h.SessionIdle("sid-a", "done", "")
	ticket.Gates = []TicketGate{{ID: "ask", State: "open"}}
	if actions := h.panelOf(ticket).Actions; len(actions) != 1 || actions[0].ID != "cancel" {
		t.Fatal(actions)
	}
	ticket.Gates = nil
	h.mu.Lock()
	h.st.Tasks["a"].Session = ""
	h.mu.Unlock()
	if actions := h.panelOf(ticket).Actions; len(actions) != 2 || actions[0].Label != "重试" {
		t.Fatal(actions)
	}
	ticket.Attempts[1].Report.Summary = "服务错误"
	if actions := h.panelOf(ticket).Actions; len(actions) != 2 || actions[0].Label != "重试" {
		t.Fatal(actions)
	}
	ticket.Gates = []TicketGate{{ID: "ask", State: "open", Options: []string{"确定"}}}
	if actions := h.panelOf(ticket).Actions; len(actions) != 1 || actions[0].Label != "确定" {
		t.Fatal(actions)
	}
}

func TestWorkerPromptHasNoFixedIndexPersona(t *testing.T) {
	for _, card := range []bool{false, true} {
		text := workerPrompt("request", card)
		if strings.Contains(text, "Index") || !strings.Contains(text, "request") || !strings.Contains(text, "mandate") {
			t.Fatal(text)
		}
	}
}

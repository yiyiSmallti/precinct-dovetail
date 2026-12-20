package main

// D7 section 4 (ADR 0008): the wire between the real sidecar, a scripted
// Alcove and the conformance fake engine — the task panel, plan.update and
// the executor list. The fake engine's rules: "ticket <id> <state> [parent]"
// emits ticket.changed; "taskx <executor> <worktree> <reuse|- > <text>"
// launches with executor/worktree; plan.update for a "no-" id answers
// applied:false.

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	alcove "github.com/yiyiSmallti/precinct-dovetail/sdk/alcove-plugin-go"
)

func engineState(t *testing.T, a *fakeAlcove) map[string]any {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(a.botDir, "fake-engine-state.json"))
	if err != nil {
		return nil
	}
	var st map[string]any
	json.Unmarshal(b, &st)
	return st
}

func panelSetup(t *testing.T) (context.Context, *fakeAlcove, func()) {
	t.Helper()
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not installed")
	}
	data := t.TempDir()
	t.Setenv("ALCOVE_DATA_DIR", data)
	t.Setenv("PRECINCT_DAILY_IDLE_AFTER", "700ms")
	ctx, cancel := context.WithCancel(context.Background())
	a := &fakeAlcove{t: t, botDir: filepath.Join(data, "bot"), items: map[string]alcove.InboxItem{},
		panel: map[string]alcove.PanelTask{}, fullCaps: true,
		providers: alcove.RuntimeProvidersResult{LocalEnabled: true, Providers: []alcove.RuntimeProviderInfo{
			{Kind: "dsh", Title: "DeepSeek", Ready: true, Builtin: true},
			{Kind: "codex", Title: "Codex(托管)", Mode: "managed", Ready: true},
			{Kind: "pi", Title: "Pi(本机)", Mode: "native", Ready: false},
		}}}
	stop := a.start(ctx)
	return ctx, a, func() { stop(); cancel() }
}

func TestPanelWire(t *testing.T) {
	ctx, a, cleanup := panelSetup(t)
	defer cleanup()

	// 1. host.hello carries the ready providers as executors (id=kind,
	// label=title, mode) and primary device; the unready pi is left out.
	a.input(ctx, "in-1", "你好")
	a.waitFor("reply", a.shows("收到：你好"))
	a.waitFor("hello executors", func() bool {
		st := engineState(t, a)
		hello, _ := st["helloResult"].(map[string]any)
		ex, _ := hello["executors"].([]any)
		return len(ex) == 2 && hello["primary"] == "device"
	})
	st := engineState(t, a)
	hello := st["helloResult"].(map[string]any)
	first := hello["executors"].([]any)[0].(map[string]any)
	if first["id"] != "dsh" || first["label"] != "DeepSeek" {
		t.Fatalf("hello executors[0] = %v", first)
	}
	second := hello["executors"].([]any)[1].(map[string]any)
	if second["id"] != "codex" || second["mode"] != "managed" {
		t.Fatalf("hello executors[1] = %v", second)
	}

	// 2. ticket.changed awaiting_start → tasks.upsert with 开工/退回 actions.
	a.input(ctx, "in-2", "ticket tk1 awaiting_start")
	a.waitFor("upsert tk1", func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		row, ok := a.panel["tk1"]
		return ok && row.State == "awaiting_start" && len(row.Actions) == 2
	})
	a.mu.Lock()
	row := a.panel["tk1"]
	a.mu.Unlock()
	if row.Actions[0].ID != "start" || row.Actions[1].ID != "return" || row.Origin != "daily" {
		t.Fatalf("row %+v", row)
	}

	// 3. onTaskEdit start → plan.update reaches the engine, accepted.
	res := a.pluginRef.OnTaskEdit("tk1", map[string]any{"action": "start"})
	if !res.Accepted {
		t.Fatalf("start edit refused: %s", res.Reason)
	}
	a.waitFor("plan.update recorded", func() bool {
		st := engineState(t, a)
		ups, _ := st["planUpdates"].([]any)
		for _, u := range ups {
			if u.(map[string]any)["id"] == "tk1" {
				return true
			}
		}
		return false
	})
	ups := engineState(t, a)["planUpdates"].([]any)
	change := ups[len(ups)-1].(map[string]any)["change"].(map[string]any)
	if change["kind"] != "start" {
		t.Fatalf("plan.update change %v", change)
	}

	// 3b. Alcove's own plan edit shapes ({executor}, {cancel: true}, {order})
	// become plan.update change kinds.
	for _, c := range []struct {
		edit map[string]any
		kind string
	}{{map[string]any{"executor": "codex-native"}, "executor"}, {map[string]any{"cancel": true}, "cancel"}, {map[string]any{"order": 1.0}, "order"}} {
		if res := a.pluginRef.OnTaskEdit("tk1", c.edit); !res.Accepted {
			t.Fatalf("edit %v refused: %s", c.edit, res.Reason)
		}
		ups := engineState(t, a)["planUpdates"].([]any)
		got := ups[len(ups)-1].(map[string]any)["change"].(map[string]any)
		if got["kind"] != c.kind || (c.kind == "executor" && got["executor"] != "codex-native") || (c.kind == "order" && got["index"] != 1.0) {
			t.Fatalf("edit %v became %v", c.edit, got)
		}
	}

	// 4. A refused plan.update passes applied:false and the reason back.
	res = a.pluginRef.OnTaskEdit("no-tk9", map[string]any{"kind": "cancel"})
	if res.Accepted || res.Reason != "fake engine refuses no-tk9" {
		t.Fatalf("refusal passthrough %+v", res)
	}

	// 4b. A ticket with a decision gate (ADR 0016): its options are buttons,
	// the detail shows the question and the runs; the first answer counts and
	// a different one later says who answered first.
	a.input(ctx, "in-g", "ticket tkg gated")
	a.waitFor("upsert tkg", func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		row, ok := a.panel["tkg"]
		return ok && len(row.Actions) == 2
	})
	a.mu.Lock()
	gated := a.panel["tkg"]
	a.mu.Unlock()
	if gated.State != "waiting" || gated.Actions[0].ID != "gate-g1-0" || gated.Actions[1].Label != "只改这一页" || !strings.Contains(gated.Detail, "等你决定") || !strings.Contains(gated.Detail, "第 1 次 · 已重试") {
		t.Fatalf("gated row %+v", gated)
	}
	if res := a.pluginRef.OnTaskEdit("tkg", map[string]any{"action": "gate-g1-1", "by": "iPhone"}); !res.Accepted {
		t.Fatalf("gate answer refused: %s", res.Reason)
	}
	if res := a.pluginRef.OnTaskEdit("tkg", map[string]any{"action": "gate-g1-0"}); res.Accepted || !strings.Contains(res.Reason, "已被iPhone") || !strings.Contains(res.Reason, "只改这一页") {
		t.Fatalf("conflicting answer %+v", res)
	}

	// 5. A done ticket's deliverable maps onto the panel's kinds (file → files).
	a.input(ctx, "in-3", "ticket tk2 done")
	a.waitFor("upsert tk2", func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		row, ok := a.panel["tk2"]
		return ok && row.State == "done" && row.Deliverable != nil
	})
	a.mu.Lock()
	done := a.panel["tk2"]
	a.mu.Unlock()
	if done.Deliverable.Kind != "files" || done.Deliverable.Summary == "" {
		t.Fatalf("deliverable %+v", done.Deliverable)
	}

	// 6. task.launch with executor/worktree → task.start fields.
	a.input(ctx, "in-4", "taskx codex wt-feat - 写后端")
	a.waitFor("first task.start", func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		return len(a.taskStarts) == 1
	})
	a.input(ctx, "in-5", "taskx pi wt-feat tx-chat-in-4 写前端")
	a.waitFor("second task.start", func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		return len(a.taskStarts) == 2
	})
	a.mu.Lock()
	one, two := a.taskStarts[0], a.taskStarts[1]
	a.mu.Unlock()
	if one.Executor != "codex" || one.Worktree != "wt-feat" {
		t.Fatalf("first task.start %+v", one)
	}
	// reuseOf is the first launch's task id, translated from the ticket id.
	if two.ReuseOf != one.ID {
		t.Fatalf("reuseOf %q, want the first task id %q", two.ReuseOf, one.ID)
	}
	if two.Executor != "pi" {
		t.Fatalf("second task.start %+v", two)
	}

	// 7. onProvidersChanged → executors.changed reaches the engine.
	a.pluginRef.OnProvidersChanged(alcove.RuntimeProvidersResult{LocalEnabled: true, Providers: []alcove.RuntimeProviderInfo{
		{Kind: "dsh", Title: "DeepSeek", Ready: true, Builtin: true},
		{Kind: "claude", Title: "Claude(本机)", Mode: "native", Ready: true},
	}})
	a.waitFor("executors.changed", func() bool {
		st := engineState(t, a)
		ex, _ := st["executors"].([]any)
		return len(ex) == 2 && ex[1].(map[string]any)["id"] == "claude"
	})

	// 8. localEnabled false clears the list.
	a.pluginRef.OnProvidersChanged(alcove.RuntimeProvidersResult{LocalEnabled: false, Providers: []alcove.RuntimeProviderInfo{
		{Kind: "dsh", Title: "DeepSeek", Ready: true, Builtin: true},
	}})
	a.waitFor("executors cleared", func() bool {
		st := engineState(t, a)
		ex, _ := st["executors"].([]any)
		return ex != nil && len(ex) == 0
	})
}

func TestPanelRestartRepush(t *testing.T) {
	ctx, a, cleanup := panelSetup(t)
	defer cleanup()

	// A non-terminal ticket, then the engine goes idle and relaunches: the
	// resend after the handshake pushes the row again.
	a.input(ctx, "in-1", "ticket tkR running")
	a.waitFor("upsert tkR", func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		_, ok := a.panel["tkR"]
		return ok
	})
	a.waitFor("idle exit", func() bool { return !a.running() })
	a.mu.Lock()
	delete(a.panel, "tkR")
	a.mu.Unlock()
	a.input(ctx, "in-2", "还在吗")
	a.waitFor("repushed after restart", func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		row, ok := a.panel["tkR"]
		return ok && row.State == "running"
	})
	time.Sleep(200 * time.Millisecond)
}

// TestPanelCancelAndDecline: a ticket left waiting on the person has a way
// off the panel. Ways it could fail: a waiting top-level row gets no 取消 (the
// 12-20 row stuck on 等你确认 with no button); a child row gets one (children
// cancel through their edits); 开工/退回 or a gate's options are pushed out or
// joined by 取消; a running or done row gets one; pressing it does not reach the engine as
// a cancel; a run the person declined leaves its ticket open; a run Alcove
// refused itself is cancelled too, though the engine is told why and decides.
func TestPanelCancelAndDecline(t *testing.T) {
	ctx, a, cleanup := panelSetup(t)
	defer cleanup()

	row := func(id string) (alcove.PanelTask, bool) {
		a.mu.Lock()
		defer a.mu.Unlock()
		r, ok := a.panel[id]
		return r, ok
	}
	actions := func(r alcove.PanelTask) []string {
		var ids []string
		for _, x := range r.Actions {
			ids = append(ids, x.ID)
		}
		return ids
	}
	cancelled := func(id string) bool {
		ups, _ := engineState(t, a)["planUpdates"].([]any)
		for _, u := range ups {
			m := u.(map[string]any)
			if m["id"] == id && m["change"].(map[string]any)["kind"] == "cancel" {
				return true
			}
		}
		return false
	}

	for i, rule := range []string{"ticket tkW waiting", "ticket tkC waiting tkW", "ticket tkD done", "ticket tkA awaiting_start", "ticket tkG gated", "ticket tkR running"} {
		a.input(ctx, "in-"+string(rune('1'+i)), rule)
		id := strings.Fields(rule)[1]
		a.waitFor("upsert "+id, func() bool { _, ok := row(id); return ok })
	}
	for id, want := range map[string]string{"tkW": "cancel", "tkC": "", "tkD": "", "tkA": "start return", "tkR": ""} {
		r, _ := row(id)
		if got := strings.Join(actions(r), " "); got != want {
			t.Fatalf("%s (%s) actions %q, want %q", id, r.State, got, want)
		}
	}
	if r, _ := row("tkW"); r.Actions[0].Label != "取消" || r.Actions[0].Style != "danger" {
		t.Fatalf("tkW's button %+v", r.Actions[0])
	}
	if r, _ := row("tkC"); !r.Editable {
		t.Fatalf("child row not editable: %+v", r)
	}
	if r, _ := row("tkG"); len(r.Actions) != 2 || slices.Contains(actions(r), "cancel") {
		t.Fatalf("gated row's actions %v, want its two options alone", actions(r))
	}

	// 取消 on the row reaches the engine as plan.update cancel.
	if res := a.pluginRef.OnTaskEdit("tkW", map[string]any{"action": "cancel"}); !res.Accepted {
		t.Fatalf("cancel refused: %s", res.Reason)
	}
	a.waitFor("tkW cancelled", func() bool { return cancelled("tkW") })

	// A run Alcove refused, then one the person declined: only the declined
	// one's ticket is ended. task.launch is taken at once; Alcove answers the
	// start after.
	launched := func(title string) string {
		var id string
		a.waitFor("launch "+title, func() bool {
			ls, _ := engineState(t, a)["taskLaunches"].([]any)
			for _, l := range ls {
				m := l.(map[string]any)
				p := m["params"].(map[string]any)
				if p["title"] == title {
					id = p["ticketId"].(string)
					return true
				}
			}
			return false
		})
		return id
	}
	a.input(ctx, "in-r", "taskx dsh wt-r - refused 不在仓库里")
	refused := launched("refused 不在仓库里")
	a.input(ctx, "in-d", "taskx dsh wt-d - declined 别在这跑")
	declined := launched("declined 别在这跑")
	a.waitFor("declined ticket cancelled", func() bool { return cancelled(declined) })
	if cancelled(refused) {
		t.Fatalf("the ticket of a run Alcove refused (%s) was cancelled", refused)
	}
}

package core

// TestRealLocalTask runs a local task from the org bot against real
// Cloister services: a stand-in daily engine attached to bothost's daily
// host asks for a local task (task.launch), the device shows the card with
// its org workspace, the user accepts, the worker session is started in that
// workspace, a follow-up reaches it, and its final answer comes back to the
// engine as task.update; a second request is declined from the card, a
// third is stopped while running. A fourth goes to the cloud from the card
// (Cloister API 1.7.0): the workspace is pushed and handed to a cloud task
// for the bot's Ticket, the answer names that task, the engine hears the
// task's own events, and the workspace is read-only here. Besides the
// variables of
// TestRealOrgWorkspace it needs:
//
//	CLOISTER_E2E_DAILY_HOST     bothost's daily host endpoint (host:port)
//	CLOISTER_E2E_SERVICE_TOKEN  CLOISTER_SERVICE_TOKEN (signs the host token)
//	CLOISTER_E2E_ORG            the org id (default org_e2e)

import (
	"bufio"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	alcove "github.com/yiyiSmallti/precinct-dovetail/sdk/alcove-plugin-go"
)

// fakeEngine is a daily-tools engine stand-in on one host connection.
type fakeEngine struct {
	conn    net.Conn
	mu      sync.Mutex
	next    int
	waiting map[int]chan map[string]any
	got     []map[string]any // host → engine requests
}

func dialEngine(t *testing.T, addr string) *fakeEngine {
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	e := &fakeEngine{conn: c, waiting: map[int]chan map[string]any{}}
	t.Cleanup(func() { c.Close() })
	go func() {
		sc := bufio.NewScanner(c)
		sc.Buffer(make([]byte, 1<<20), 1<<22)
		for sc.Scan() {
			var f map[string]any
			if json.Unmarshal(sc.Bytes(), &f) != nil {
				continue
			}
			if f["method"] != nil {
				e.mu.Lock()
				e.got = append(e.got, f)
				e.mu.Unlock()
				res := map[string]any{"ok": true}
				if f["method"] == "source.deliver" {
					res = map[string]any{"accepted": true, "duplicate": false}
				}
				b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": f["id"], "result": res})
				c.Write(append(b, '\n'))
				continue
			}
			id, _ := f["id"].(float64)
			e.mu.Lock()
			ch := e.waiting[int(id)]
			e.mu.Unlock()
			if ch != nil {
				ch <- f
			}
		}
	}()
	return e
}

func (e *fakeEngine) request(method string, params any) chan map[string]any {
	e.mu.Lock()
	e.next++
	id := e.next
	ch := make(chan map[string]any, 1)
	e.waiting[id] = ch
	e.mu.Unlock()
	b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
	e.conn.Write(append(b, '\n'))
	return ch
}

func (e *fakeEngine) updates(task string) []map[string]any {
	e.mu.Lock()
	defer e.mu.Unlock()
	var out []map[string]any
	for _, f := range e.got {
		if p, _ := f["params"].(map[string]any); f["method"] == "task.update" && p["taskId"] == task {
			out = append(out, p["event"].(map[string]any))
		}
	}
	return out
}

func hostAnswer(t *testing.T, ch chan map[string]any, d time.Duration) map[string]any {
	t.Helper()
	select {
	case f := <-ch:
		if f["error"] != nil {
			t.Fatalf("engine request failed: %v", f["error"])
		}
		r, _ := f["result"].(map[string]any)
		return r
	case <-time.After(d):
		t.Fatal("no answer from the host")
	}
	return nil
}

func hostToken(key, user, runner, org string) string {
	p, _ := json.Marshal(map[string]string{"u": user, "r": runner, "o": org})
	pb := base64.RawURLEncoding.EncodeToString(p)
	m := hmac.New(sha256.New, []byte(key))
	m.Write([]byte("daily-host/1|" + pb))
	return pb + "." + base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}

func TestRealLocalTask(t *testing.T) {
	realEnv(t)
	addr, key := os.Getenv("CLOISTER_E2E_DAILY_HOST"), os.Getenv("CLOISTER_E2E_SERVICE_TOKEN")
	if addr == "" || key == "" {
		t.Skip("CLOISTER_E2E_DAILY_HOST / CLOISTER_E2E_SERVICE_TOKEN not set")
	}
	org := os.Getenv("CLOISTER_E2E_ORG")
	if org == "" {
		org = "org_e2e"
	}
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "项目资料")
	os.MkdirAll(dir, 0o755)
	h := newFakeHost()
	h.ws = []alcove.Workspace{{ID: "wL", Name: "项目资料", Dir: dir, Profile: "default"}}
	c := realJoin(t, "张三的笔记本", h)
	c.loadWorkspaces(ctx)
	b, _ := json.Marshal(map[string]any{"values": map[string]any{"mark:wL": "new:internal"}})
	if err := c.UIAction(ctx, SettingsID, "mark_apply:wL", b); err != nil {
		t.Fatal(err)
	}
	if h.owner("wL") != PluginName {
		t.Fatal("workspace not attached")
	}
	c.mu.Lock()
	user := c.st.OrgUserID
	c.mu.Unlock()

	eng := dialEngine(t, addr)
	hello := hostAnswer(t, eng.request("host.hello", map[string]any{"protocol": "daily-tools-host/1", "token": hostToken(key, user, "dr_lt", org),
		"engine": map[string]any{"version": "t", "schemaVersion": 1}}), 10*time.Second)
	if caps, _ := json.Marshal(hello["capabilities"]); !strings.Contains(string(caps), "task.local") {
		t.Fatalf("host.hello without task.local: %v", hello)
	}
	launch := func(n string) chan map[string]any {
		prompt, _ := json.Marshal(map[string]any{"ticket_id": "tkt_" + n, "title": "整理资料 " + n, "assignment": "把项目资料目录里的文件列个清单"})
		return eng.request("task.launch", map[string]any{"taskId": "asg_" + n, "ticketId": "tkt_" + n, "assignmentId": "asg_" + n, "prompt": string(prompt), "title": "整理资料 " + n})
	}
	card := func(id string) alcove.InboxItem {
		it, _ := h.item(localCardPrefix + id)
		return it
	}
	hasAction := func(id, action string) bool {
		if card(id).Card == nil {
			return false
		}
		for _, a := range card(id).Card.Actions {
			if a.ID == action {
				return true
			}
		}
		return false
	}

	// ---------- accept: the worker runs in the org workspace ----------
	r1 := launch("1")
	waitFor(t, "launch card", 15*time.Second, func() bool { return card("asg_1").Card != nil && hasAction("asg_1", "run:wL") })
	if body := card("asg_1").Card.Body; !strings.Contains(body, "文件列个清单") || !hasAction("asg_1", "decline") {
		t.Fatalf("card: %+v", card("asg_1").Card)
	}
	if err := c.UIAction(ctx, localCardPrefix+"asg_1", "run:wL", nil); err != nil {
		t.Fatal(err)
	}
	if res := hostAnswer(t, r1, 10*time.Second); res["accepted"] != true {
		t.Fatalf("launch answer: %v", res)
	}
	h.mu.Lock()
	prompts := append([]string(nil), h.prompts...)
	h.mu.Unlock()
	if len(prompts) != 1 || !strings.HasPrefix(prompts[0], "wL|task-asg_1|") || !strings.Contains(prompts[0], "tkt_1") {
		t.Fatalf("session prompts: %v", prompts)
	}
	waitFor(t, "started", 15*time.Second, func() bool { return len(eng.updates("asg_1")) >= 1 })
	if !hasAction("asg_1", "stop") {
		t.Fatalf("running card: %+v", card("asg_1").Card)
	}

	// A follow-up reaches the running session.
	if res := hostAnswer(t, eng.request("task.input", map[string]any{"taskId": "asg_1", "inputId": "trg_f1", "text": "顺便标出最大的文件"}), 10*time.Second); res["delivered"] != true {
		t.Fatalf("input: %v", res)
	}
	waitFor(t, "follow-up prompt", 15*time.Second, func() bool {
		h.mu.Lock()
		defer h.mu.Unlock()
		return len(h.prompts) == 2 && strings.Contains(h.prompts[1], "顺便标出最大的文件")
	})

	// The session goes idle: its answer is the final report.
	c.SessionIdle(alcove.SessionIdle{WorkspaceID: "wL", SessionID: "task-asg_1", Text: "共 3 个文件，最大的是 q3.csv。"})
	waitFor(t, "final report", 15*time.Second, func() bool { return len(eng.updates("asg_1")) >= 2 })
	ups := eng.updates("asg_1")
	if ups[0]["kind"] != "started" || ups[1]["kind"] != "report" || ups[1]["final"] != true || ups[1]["text"] != "共 3 个文件，最大的是 q3.csv。" {
		t.Fatalf("updates: %v", ups)
	}
	if len(card("asg_1").Card.Actions) != 0 || !strings.Contains(card("asg_1").Card.Body, "已完成") {
		t.Fatalf("done card: %+v", card("asg_1").Card)
	}

	// ---------- decline from the card ----------
	r2 := launch("2")
	waitFor(t, "second card", 15*time.Second, func() bool { return hasAction("asg_2", "decline") })
	if err := c.UIAction(ctx, localCardPrefix+"asg_2", "decline", nil); err != nil {
		t.Fatal(err)
	}
	if res := hostAnswer(t, r2, 10*time.Second); res["accepted"] != false {
		t.Fatalf("declined launch: %v", res)
	}
	if !strings.Contains(card("asg_2").Card.Body, "已拒绝") {
		t.Fatalf("declined card: %+v", card("asg_2").Card)
	}

	// ---------- stopped by the engine while running ----------
	r3 := launch("3")
	waitFor(t, "third card", 15*time.Second, func() bool { return hasAction("asg_3", "run:wL") })
	c.UIAction(ctx, localCardPrefix+"asg_3", "run:wL", nil)
	hostAnswer(t, r3, 10*time.Second)
	hostAnswer(t, eng.request("task.stop", map[string]any{"taskId": "asg_3", "reason": "不需要了"}), 10*time.Second)
	waitFor(t, "cancel", 15*time.Second, func() bool {
		h.mu.Lock()
		defer h.mu.Unlock()
		return len(h.cancels) == 1 && h.cancels[0] == "wL|task-asg_3"
	})
	waitFor(t, "ended event", 15*time.Second, func() bool {
		u := eng.updates("asg_3")
		return len(u) >= 2 && u[len(u)-1]["kind"] == "ended"
	})
	// The cancelled session's idle notice is not reported.
	c.SessionIdle(alcove.SessionIdle{WorkspaceID: "wL", SessionID: "task-asg_3", Error: "回合结束：aborted"})
	time.Sleep(time.Second)
	if u := eng.updates("asg_3"); len(u) != 2 {
		t.Fatalf("updates after stop: %v", u)
	}
	t.Logf("asg_1 updates %v; asg_3 updates %v", eng.updates("asg_1"), eng.updates("asg_3"))

	// ---------- sent to the cloud from the card ----------
	os.WriteFile(filepath.Join(dir, "清单.md"), []byte("# 清单\n"), 0o644)
	r4 := launch("4")
	waitFor(t, "cloud button", 15*time.Second, func() bool { return hasAction("asg_4", "cloud:wL") })
	if err := c.UIAction(ctx, localCardPrefix+"asg_4", "cloud:wL", nil); err != nil {
		t.Fatal(err)
	}
	if res := hostAnswer(t, r4, 30*time.Second); res["accepted"] != true {
		t.Fatalf("launch answer: %v", res)
	}
	c.mu.Lock()
	lt, w := *c.st.LocalTasks["asg_4"], *c.st.Workspaces["wL"]
	c.mu.Unlock()
	if lt.State != "cloud" || lt.CloudTask == "" || w.holding() || w.Holder.Kind != "task" || w.Holder.ID != lt.CloudTask {
		t.Fatalf("after sending to the cloud: task %+v, workspace %+v", lt, w)
	}
	if env, _ := c.LaunchHook(ctx, "wL"); env[EnvReadOnly] != "1" {
		t.Fatalf("launch env while the cloud task runs: %v", env)
	}
	if body := card("asg_4").Card.Body; !strings.Contains(body, "已派到云端") || len(card("asg_4").Card.Actions) != 0 {
		t.Fatalf("card in the cloud: %+v", card("asg_4").Card)
	}
	if it, _ := h.item(taskCardPrefix + lt.CloudTask); it.Card == nil || !strings.Contains(it.Card.Title, "整理资料 4") {
		t.Fatalf("task card: %+v", it.Card)
	}
	// The engine hears the cloud task, not this device: started first.
	waitFor(t, "the cloud task's started", 30*time.Second, func() bool {
		u := eng.updates("asg_4")
		return len(u) >= 1 && u[0]["kind"] == "started" && u[0]["id"] == lt.CloudTask+":1"
	})
	if os.Getenv("CLOISTER_E2E_TASKS") == "1" {
		// A real sandbox: the stand-in runner finishes the task; the result
		// comes back into the folder and the engine gets the final report.
		waitFor(t, "the final report", 120*time.Second, func() bool {
			u := eng.updates("asg_4")
			return len(u) > 0 && u[len(u)-1]["final"] == true && u[len(u)-1]["state"] == "ready"
		})
		waitFor(t, "the workspace back", 60*time.Second, func() bool {
			c.mu.Lock()
			defer c.mu.Unlock()
			return c.st.Workspaces["wL"].holding()
		})
		if b, _ := os.ReadFile(filepath.Join(dir, "notes.md")); !strings.Contains(string(b), "- run at") {
			t.Fatalf("the task's result was not pulled back: %q", b)
		}
	}
	t.Logf("asg_4 in the cloud as %s; updates %v", lt.CloudTask, eng.updates("asg_4"))
}

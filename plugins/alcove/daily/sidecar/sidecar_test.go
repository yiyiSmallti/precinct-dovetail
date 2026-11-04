package main

// Runs the sidecar against a scripted Alcove (this file) and the
// daily-tools conformance fake engine (bundles/daily-tools/conformance/
// fake-engine.mjs), which Alcove's runtime.ensure starts the way it would
// start dsh --profile daily: cwd = bot workspace, DAILY_TOOLS_HOST* in env.

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	alcove "github.com/yiyiSmallti/precinct-dovetail/sdk/alcove-plugin-go"
	"github.com/yiyiSmallti/precinct-dovetail/sdk/alcove-plugin-go/jsonrpc"
)

type fakeAlcove struct {
	t        *testing.T
	botDir   string
	conn     *jsonrpc.Conn
	mu       sync.Mutex
	items    map[string]alcove.InboxItem
	order    []string
	launches int
	engine   *exec.Cmd
	exited   chan struct{}
	logs     []string
}

func (a *fakeAlcove) Request(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	switch method {
	case "runtime.ensure":
		var q struct {
			Profile string            `json:"profile"`
			Cwd     string            `json:"cwd"`
			Env     map[string]string `json:"env"`
		}
		json.Unmarshal(raw, &q)
		if q.Profile != "daily" || q.Cwd != a.botDir || q.Env["DAILY_TOOLS_HOST"] == "" || q.Env["DAILY_TOOLS_HOST_TOKEN"] == "" {
			return nil, jsonrpc.Errorf(jsonrpc.CodeInvalidParams, "bad ensure %s", raw)
		}
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.engine != nil {
			return map[string]string{"runtimeId": "rt"}, nil
		}
		engine, _ := filepath.Abs("../../../../bundles/daily-tools/conformance/fake-engine.mjs")
		cmd := exec.Command("node", engine)
		cmd.Dir = q.Cwd
		cmd.Env = os.Environ()
		for k, v := range q.Env {
			cmd.Env = append(cmd.Env, k+"="+v)
		}
		cmd.Stderr = os.Stderr
		if err := cmd.Start(); err != nil {
			return nil, err
		}
		a.launches++
		a.engine = cmd
		exited := make(chan struct{})
		a.exited = exited
		go func() {
			cmd.Wait()
			a.mu.Lock()
			a.engine = nil
			a.mu.Unlock()
			close(exited)
		}()
		return map[string]string{"runtimeId": "rt"}, nil
	case "inbox.post":
		var it alcove.InboxItem
		json.Unmarshal(raw, &it)
		if it.ID == "" {
			return nil, jsonrpc.Errorf(jsonrpc.CodeInvalidParams, "item needs id")
		}
		a.mu.Lock()
		if _, ok := a.items[it.ID]; !ok {
			a.order = append(a.order, it.ID)
		}
		a.items[it.ID] = it
		a.mu.Unlock()
		return struct{}{}, nil
	case "log":
		return struct{}{}, nil
	}
	return nil, jsonrpc.Errorf(jsonrpc.CodeMethodNotFound, "%s", method)
}

func (a *fakeAlcove) Notify(method string, raw json.RawMessage) {
	if method == "log" {
		a.mu.Lock()
		a.logs = append(a.logs, string(raw))
		a.mu.Unlock()
	}
}

// texts lists the conversation view in post order.
func (a *fakeAlcove) texts() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	var out []string
	for _, id := range a.order {
		it := a.items[id]
		if it.Card != nil {
			out = append(out, it.Card.Title+" "+it.Card.Body)
		} else {
			out = append(out, it.Text)
		}
	}
	return out
}

func (a *fakeAlcove) running() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.engine != nil
}

func (a *fakeAlcove) waitFor(what string, cond func() bool) {
	a.t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			a.mu.Lock()
			a.t.Fatalf("timed out waiting for %s; view %q; logs %v", what, a.order, a.logs)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func (a *fakeAlcove) shows(text string) func() bool {
	return func() bool {
		for _, s := range a.texts() {
			if strings.Contains(s, text) {
				return true
			}
		}
		return false
	}
}

// start runs one sidecar instance and completes the handshake.
func (a *fakeAlcove) start(ctx context.Context) (stop func()) {
	a.t.Helper()
	toPlugin, alcoveOut := io.Pipe()
	alcoveIn, fromPlugin := io.Pipe()
	p := &plugin{}
	done := make(chan struct{})
	go func() {
		alcove.ServeStream(ctx, toPlugin, fromPlugin, p)
		p.stop()
		fromPlugin.Close()
		close(done)
	}()
	a.conn = jsonrpc.New(alcoveIn, alcoveOut, a)
	go a.conn.Serve(ctx)
	var ready alcove.Ready
	err := a.conn.Call(ctx, "hello", alcove.Hello{Protocol: 1, AlcoveVersion: "0.1.0", DshVersion: "0.2.1-rc.5",
		GrantedCaps: []string{"settings_page", "inbox", "runtime_launch_hook", "background", "workspace_hook"}}, &ready)
	if err != nil || ready.Name != Name {
		a.t.Fatalf("hello: %v %+v", err, ready)
	}
	return func() {
		a.conn.Call(ctx, "shutdown", struct{}{}, nil)
		<-done
		alcoveOut.Close()
	}
}

func (a *fakeAlcove) input(ctx context.Context, id, text string) {
	a.t.Helper()
	if err := a.conn.Call(ctx, "onInboxInput", alcove.InboxInput{ID: id, Text: text, TS: time.Now().UTC().Format(time.RFC3339)}, nil); err != nil {
		a.t.Fatalf("onInboxInput %s: %v", id, err)
	}
}

func TestDailySidecarWithFakeEngine(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not installed")
	}
	data := t.TempDir()
	t.Setenv("ALCOVE_DATA_DIR", data)
	t.Setenv("PRECINCT_DAILY_IDLE_AFTER", "700ms")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	a := &fakeAlcove{t: t, botDir: filepath.Join(data, "bot"), items: map[string]alcove.InboxItem{}}
	defer func() {
		a.mu.Lock()
		if a.engine != nil {
			a.engine.Process.Kill()
		}
		a.mu.Unlock()
	}()

	stop := a.start(ctx)

	// 1. The first input starts the turn process and gets a reply.
	a.input(ctx, "in-1", "你好")
	a.waitFor("reply 1", a.shows("收到：你好"))

	// 2. A reminder 2 s out; the engine acknowledges it.
	a.input(ctx, "in-2", "remind 2000 喝水")
	a.waitFor("ack", a.shows("好的，到点提醒你：喝水"))

	// 3. Idle: the host asks the engine to exit before the reminder is due.
	a.waitFor("idle exit", func() bool { return !a.running() })

	// 4. The reminder is shown by the host alone; the engine stays down.
	a.waitFor("reminder", a.shows("⏰ 提醒 喝水"))
	time.Sleep(300 * time.Millisecond)
	if a.running() || a.launches != 1 {
		t.Fatalf("a one-shot reminder must not start the engine (launches %d)", a.launches)
	}

	// 5. The next input starts it again; the reply arrives and schedule.fired
	// reaches the engine, which drops the one-shot schedule.
	a.input(ctx, "in-3", "还在吗")
	a.waitFor("reply 3", a.shows("收到：还在吗"))
	a.waitFor("schedule.fired applied", func() bool {
		b, _ := os.ReadFile(filepath.Join(a.botDir, "fake-engine-state.json"))
		var st struct {
			Schedules map[string]any `json:"schedules"`
		}
		json.Unmarshal(b, &st)
		return st.Schedules != nil && len(st.Schedules) == 0
	})
	if a.launches != 2 {
		t.Fatalf("launches = %d, want 2", a.launches)
	}

	// 6. Alcove resends an input it got no answer for: stored once.
	a.input(ctx, "in-3", "还在吗")
	time.Sleep(300 * time.Millisecond)
	n := 0
	for _, s := range a.texts() {
		if strings.Contains(s, "收到：还在吗") {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("resent input answered %d times", n)
	}

	// 7. The sidecar restarts (Alcove restart): the dedup and schedule
	// ledger survive in the bot workspace.
	a.waitFor("idle exit 2", func() bool { return !a.running() })
	stop()
	stop = a.start(ctx)
	defer stop()
	a.input(ctx, "in-3", "还在吗")
	a.input(ctx, "in-4", "最后一句")
	a.waitFor("reply 4", a.shows("收到：最后一句"))
	if got := a.texts(); len(got) != 5 {
		t.Fatalf("view = %q, want 5 entries", got)
	}
	if _, err := os.Stat(filepath.Join(a.botDir, "alcove-daily-host.json")); err != nil {
		t.Fatal(err)
	}
}

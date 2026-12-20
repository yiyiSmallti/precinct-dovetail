package core

// Runs Core against a fake Cloister (HTTP + SSE, this file), a recording
// Alcove host and a fake daily sidecar on the org link, which records what
// cloister has the daily assistant show (org.notify) in the host's items.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yiyiSmallti/precinct-dovetail/plugins/alcove/cloister/internal/cloister"
	"github.com/yiyiSmallti/precinct-dovetail/plugins/alcove/cloister/internal/orglink"
	alcove "github.com/yiyiSmallti/precinct-dovetail/sdk/alcove-plugin-go"
	"github.com/yiyiSmallti/precinct-dovetail/sdk/alcove-plugin-go/jsonrpc"
)

// ---------- fake Cloister ----------

type fakeCloister struct {
	gatewayURL string
	t          *testing.T
	srv        *httptest.Server

	mu         sync.Mutex
	approved   bool
	revoked    bool
	refresh    string // the current refresh token
	gen        int
	policyV    int
	policyGets int
	instances  []map[string]any
	outbox     []map[string]any // POST /v1/bot/outbox bodies
	messages   []map[string]any // POST /v1/bot/messages bodies
	actions    []string
	activated  []string
	lastEvent  []string // Last-Event-ID of each stream request
	events     chan string
	streamDone chan struct{} // closed to end the current stream
	streams    int
	left       bool
	// The departure export (POST /v1/access/export[/workspace]): nil
	// export means there never is one; the first exportAfter requests are
	// answered 404 as while Cloister has not written it yet.
	export       []byte
	exportWS     []byte
	exportAfter  int
	exportDenied bool
	exportCalls  int      // requests for the export itself
	exportTokens []string // the refresh tokens presented, in order
	// projects, when set, answers authorized /v1/projects/… requests
	// (handled true); the lock is held.
	projects func(w http.ResponseWriter, r *http.Request, path string) bool
	// handler, when set, takes every request in place of serve.
	handler atomic.Pointer[http.Handler]
}

func newFakeCloister(t *testing.T) *fakeCloister {
	f := &fakeCloister{t: t, policyV: 1, events: make(chan string, 16), streamDone: make(chan struct{}),
		instances: []map[string]any{{"instance_id": "bi_cloud_u1", "org_user_id": "u1", "kind": "cloud", "state": "active", "last_seen": "2026-11-01T00:00:00Z"}}}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if h := f.handler.Load(); h != nil {
			(*h).ServeHTTP(w, r)
			return
		}
		f.serve(w, r)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeCloister) token() string { return fmt.Sprintf("org-%d", f.gen) }

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func apiErr(w http.ResponseWriter, status int, code string, wipe bool) {
	writeJSON(w, status, map[string]any{"error": code, "message": code, "wipe": wipe})
}

func (f *fakeCloister) grant() map[string]any {
	f.gen++
	f.refresh = fmt.Sprintf("rt-%d", f.gen)
	g := map[string]any{"org_id": "org_t", "org_user_id": "u1", "display_name": "张三", "department": "研发部", "device_id": "dev_1", "device_state": "pending", "refresh_token": f.refresh}
	if f.approved {
		g["device_state"], g["org_token"], g["expires_at"] = "approved", f.token(), time.Now().Add(15*time.Minute).UTC().Format(time.RFC3339)
	}
	return g
}

func (f *fakeCloister) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	var body map[string]any
	raw, _ := io.ReadAll(r.Body)
	json.Unmarshal(raw, &body)
	r.Body = io.NopCloser(bytes.NewReader(raw))
	authed := r.Header.Get("Authorization") == "Bearer "+f.token() && f.approved && !f.revoked
	p := r.URL.Path
	if f.projects != nil && authed && (strings.HasPrefix(p, "/v1/projects/") || strings.HasPrefix(p, "/v1/sync/")) && f.projects(w, r, p) {
		f.mu.Unlock()
		return
	}
	switch {
	case p == "/v1/access/wecom/authorize":
		q := r.URL.Query()
		u, _ := url.Parse(q.Get("redirect_uri"))
		u.RawQuery = url.Values{"code": {"wecom-code"}, "state": {q.Get("state")}}.Encode()
		f.mu.Unlock()
		http.Redirect(w, r, u.String(), http.StatusFound)
		return
	case p == "/v1/access/join":
		dev, _ := body["device"].(map[string]any)
		if code, ok := body["invite_code"]; ok && code != "TEST-CODE" {
			apiErr(w, 401, "unauthorized", false)
		} else if (body["code"] != "wecom-code" && body["invite_code"] != "TEST-CODE") || dev["name"] != "测试机" || dev["platform"] == "" {
			apiErr(w, 400, "invalid_request", false)
		} else {
			writeJSON(w, 200, f.grant())
		}
	case p == "/v1/access/refresh":
		switch {
		case f.revoked:
			apiErr(w, 401, "revoked", true)
		case body["refresh_token"] != f.refresh:
			apiErr(w, 401, "unauthorized", false)
		case !f.approved:
			apiErr(w, 403, "device_pending", false)
		default:
			writeJSON(w, 200, f.grant())
		}
	case p == "/v1/access/export" || p == "/v1/access/export/workspace":
		// Not authenticated by an org_token: the member has left.
		tok, _ := body["refresh_token"].(string)
		f.exportTokens = append(f.exportTokens, tok)
		ws := strings.HasSuffix(p, "/workspace")
		if !ws {
			f.exportCalls++
		}
		switch {
		case f.exportDenied:
			apiErr(w, 401, "unauthorized", false)
		case f.export == nil || f.exportCalls <= f.exportAfter || (ws && f.exportWS == nil):
			apiErr(w, 404, "not_found", false)
		case ws:
			w.Header().Set("Content-Type", "application/gzip")
			w.Write(f.exportWS)
		default:
			w.Header().Set("Content-Type", "application/json")
			w.Write(f.export)
		}
	case !authed:
		apiErr(w, 401, "unauthorized", false)
	case p == "/v1/access/bot-gateway-token" || p == "/v1/access/gateway-token":
		writeJSON(w, 200, map[string]any{"gateway_url": f.gatewayURL, "gateway_token": "test", "expires_at": time.Now().Add(time.Hour)})
	case p == "/v1/access/policy":
		f.policyGets++
		if r.Header.Get("If-None-Match") == fmt.Sprintf("%q", fmt.Sprint(f.policyV)) {
			w.WriteHeader(304)
			break
		}
		writeJSON(w, 200, map[string]any{"policy_version": f.policyV, "org_id": "org_t", "org_user_id": "u1", "issued_at": "2026-11-01T00:00:00Z",
			"rules": map[string]any{"executors": map[string]any{"local": map[string]any{"enabled": f.policyV == 1}, "permission": map[string]any{"max": "ask"}}}})
	case p == "/v1/access/leave":
		f.left = true
		w.WriteHeader(204)
	case p == "/v1/access/stream":
		f.streams++
		f.lastEvent = append(f.lastEvent, r.Header.Get("Last-Event-ID"))
		done := f.streamDone
		f.mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(200)
		fmt.Fprint(w, ": connected\n\n")
		w.(http.Flusher).Flush()
		for {
			select {
			case ev := <-f.events:
				fmt.Fprintf(w, "event: x\ndata: %s\n\n", ev)
				w.(http.Flusher).Flush()
			case <-done:
				return
			case <-r.Context().Done():
				return
			}
		}
	case p == "/v1/bot/instances" && r.Method == "GET":
		writeJSON(w, 200, f.instances)
	case p == "/v1/bot/instances" && r.Method == "POST":
		in := map[string]any{"instance_id": "bi_dev_1", "org_user_id": "u1", "kind": "device", "device_id": body["device_id"], "display_name": body["display_name"], "state": "standby", "last_seen": "2026-11-01T00:00:00Z"}
		f.instances = append(f.instances, in)
		writeJSON(w, 201, in)
	case strings.HasPrefix(p, "/v1/bot/instances/") && strings.HasSuffix(p, "/activate"):
		id := strings.TrimSuffix(strings.TrimPrefix(p, "/v1/bot/instances/"), "/activate")
		f.activated = append(f.activated, id)
		var out map[string]any
		for _, in := range f.instances {
			in["state"] = "standby"
			if in["instance_id"] == id {
				in["state"], out = "active", in
			}
		}
		writeJSON(w, 200, out)
	case p == "/v1/bot/messages":
		f.messages = append(f.messages, body)
		writeJSON(w, 202, map[string]any{})
	case strings.HasPrefix(p, "/v1/bot/actions/"):
		f.actions = append(f.actions, strings.TrimPrefix(p, "/v1/bot/actions/")+":"+fmt.Sprint(body["message_id"])+":"+fmt.Sprint(body["kind"]))
		w.WriteHeader(204)
	case p == "/v1/bot/outbox":
		f.outbox = append(f.outbox, body)
		msgs, _ := body["messages"].([]any)
		writeJSON(w, 200, map[string]any{"accepted": len(msgs)})
	default:
		apiErr(w, 404, "not_found", false)
	}
	f.mu.Unlock()
}

func (f *fakeCloister) push(ev map[string]any) {
	b, _ := json.Marshal(ev)
	f.events <- string(b)
}

// endStream closes the current event stream (the client reconnects).
func (f *fakeCloister) endStream() {
	f.mu.Lock()
	close(f.streamDone)
	f.streamDone = make(chan struct{})
	f.mu.Unlock()
}

func (f *fakeCloister) with(fn func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn()
}

// ---------- recording Alcove host ----------

type fakeHost struct {
	mu sync.Mutex
	// items are what the daily assistant shows for cloister, by id;
	// issues the Issue an org.notify said its item is about.
	items    map[string]alcove.InboxItem
	issues   map[string]*orglink.Issue
	page     map[string]any
	settings map[string]json.RawMessage
	logs     []string
	ws       []alcove.Workspace
	prompts  []string
	cancels  []string
	opened   []string // sign-in pages opened in the browser
	// onUIUpdate, when set, runs as a page update arrives, before it is
	// taken: a test holds one up there to make two of them overlap.
	onUIUpdate func()
	// attaches are the workspace.attach calls, in order. Alcove stops the
	// workspace's runtime on each one.
	attaches []string
	// onAttach, when set, runs inside workspace.attach, standing for the
	// time Alcove takes to stop a runtime.
	onAttach func()
	// failAttach is how many of the next workspace.attach calls fail;
	// attachTries counts every call, failed ones included.
	failAttach, attachTries int
	tasks                   map[string]alcove.PanelTask
	// starts are the task.start calls; startAnswer answers them (accepted
	// in the request's workspace when nil).
	starts      []alcove.TaskRequest
	startAnswer func(alcove.TaskRequest) alcove.TaskStart
	// onPrompt, when set, runs inside session.prompt, before it answers.
	onPrompt func(ws, session string)
	// ledger stands for Alcove's session ledger (session_export,
	// real_sessions_test.go); nil answers nothing.
	ledger *fakeLedger
	// layers stands for Alcove's session layers (ADR 0015); nil: no
	// workspace runs in layers.
	layers *fakeLayers
	// flush, when set, answers layers.flush (merged count or the host's
	// error); nil: nothing waits.
	flush func(ws string) (int, error)
}

// fakeLayers answers layers.*: the workspaces whose sessions run in layers
// and each session's snapshot (a folder and the commit it holds).
type fakeLayers struct {
	on        map[string]bool
	snapshots map[string]alcove.LayerSnapshot // by workspace|session
	taken     []string
}

func (h *fakeHost) LayersState(_ context.Context, ws string) (alcove.LayerState, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return alcove.LayerState{Layers: h.layers != nil && h.layers.on[ws]}, nil
}

func (h *fakeHost) LayersFlush(_ context.Context, ws string) (int, error) {
	h.mu.Lock()
	f := h.flush
	h.mu.Unlock()
	if f == nil {
		return 0, nil
	}
	return f(ws)
}

func (h *fakeHost) LayersPurge(context.Context, string) error { return nil }

func (h *fakeHost) LayersSnapshot(_ context.Context, ws, session string) (alcove.LayerSnapshot, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.layers == nil || !h.layers.on[ws] {
		return alcove.LayerSnapshot{}, fmt.Errorf("workspace %s has no session layers", ws)
	}
	snap, ok := h.layers.snapshots[ws+"|"+session]
	if !ok {
		return alcove.LayerSnapshot{}, fmt.Errorf("session %s of %s has no session layer", session, ws)
	}
	h.layers.taken = append(h.layers.taken, ws+"|"+session)
	return snap, nil
}

func newFakeHost() *fakeHost {
	return &fakeHost{items: map[string]alcove.InboxItem{}, settings: map[string]json.RawMessage{}}
}

func (h *fakeHost) UIUpdate(_ context.Context, id string, data any) error {
	if id != SettingsID {
		return nil
	}
	b, _ := json.Marshal(data)
	h.mu.Lock()
	hook := h.onUIUpdate
	h.mu.Unlock()
	if hook != nil {
		hook()
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	json.Unmarshal(b, &h.page)
	return nil
}

func (h *fakeHost) SettingsWrite(_ context.Context, ns string, v any) error {
	b, _ := json.Marshal(v)
	h.mu.Lock()
	defer h.mu.Unlock()
	h.settings[ns] = b
	return nil
}

func (h *fakeHost) WorkspaceList(context.Context) ([]alcove.Workspace, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]alcove.Workspace(nil), h.ws...), nil
}

// tasks are the panel rows the plugin pushed (task_source), by id.
// panelButtonID is Alcove's rule for a panel button id
// (internal/plugins/sidecar/api.go): Alcove rejects the whole row otherwise.
var panelButtonID = regexp.MustCompile(`^[a-z0-9_-]{1,32}$`)

func (h *fakeHost) UpsertTask(_ context.Context, t alcove.PanelTask) error {
	for _, a := range t.Actions {
		if !panelButtonID.MatchString(a.ID) {
			return fmt.Errorf("按钮 id %q 由小写字母、数字、_ 和 - 组成，不超过 32 字", a.ID)
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.tasks == nil {
		h.tasks = map[string]alcove.PanelTask{}
	}
	h.tasks[t.ID] = t
	return nil
}

func (h *fakeHost) RemoveTask(_ context.Context, id string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.tasks, id)
	return nil
}

func (h *fakeHost) panelTask(id string) (alcove.PanelTask, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	t, ok := h.tasks[id]
	return t, ok
}

// WorkspaceAttach and WorkspaceDetach record the owner like Alcove does.
func (h *fakeHost) WorkspaceAttach(_ context.Context, id string) error {
	h.mu.Lock()
	h.attachTries++
	if h.failAttach > 0 {
		h.failAttach--
		h.mu.Unlock()
		return errors.New("alcove is busy")
	}
	h.attaches = append(h.attaches, id)
	hook := h.onAttach
	h.mu.Unlock()
	if hook != nil {
		hook()
	}
	return h.setOwner(id, PluginName)
}

func (h *fakeHost) WorkspaceDetach(_ context.Context, id string) error {
	return h.setOwner(id, "")
}

func (h *fakeHost) setOwner(id, owner string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	for i := range h.ws {
		if h.ws[i].ID == id {
			h.ws[i].Owner = owner
		}
	}
	return nil
}

func (h *fakeHost) owner(id string) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, w := range h.ws {
		if w.ID == id {
			return w.Owner
		}
	}
	return "?"
}

func (h *fakeHost) Log(level, msg string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.logs = append(h.logs, level+": "+msg)
}

func (h *fakeHost) policy() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return string(h.settings["policy"])
}

func (h *fakeHost) item(id string) (alcove.InboxItem, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	it, ok := h.items[id]
	return it, ok
}

// ---------- fake daily sidecar (org link) ----------

type fakeDaily struct {
	mu       sync.Mutex
	hello    map[string]any
	primary  []bool
	triggers []map[string]any
	// localEvents are the device-run project task events cloister handed
	// over (org.project.local_events).
	localEvents []map[string]any
	conn        *jsonrpc.Conn
	// reply decides what to do with a delivered trigger.
	reply func(d *fakeDaily, trig map[string]any, turn string)
	// holdDeliver, when set, holds the org.deliver answer until closed.
	holdDeliver chan struct{}
}

func startFakeDaily(t *testing.T, linkFile string, h *fakeHost) *fakeDaily {
	d := &fakeDaily{}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	os.MkdirAll(filepath.Dir(linkFile), 0o700)
	b, _ := json.Marshal(map[string]string{"endpoint": ln.Addr().String(), "token": "link-token"})
	os.WriteFile(linkFile, b, 0o600)
	go func() {
		for {
			nc, err := ln.Accept()
			if err != nil {
				return
			}
			var conn *jsonrpc.Conn
			conn = jsonrpc.New(nc, nc, jsonrpc.HandlerFuncs{OnRequest: func(ctx context.Context, method string, raw json.RawMessage) (any, error) {
				var p map[string]any
				json.Unmarshal(raw, &p)
				d.mu.Lock()
				defer d.mu.Unlock()
				switch method {
				case "org.hello":
					if p["token"] != "link-token" || p["protocol"] != "daily-org/1" {
						return nil, jsonrpc.Errorf(-32012, "unauthorized")
					}
					d.hello, d.conn = p, conn
					return map[string]any{"protocol": "daily-org/1"}, nil
				case "org.project.local_events":
					var evs []map[string]any
					json.Unmarshal(raw, &evs)
					d.localEvents = append(d.localEvents, evs...)
					return map[string]any{"ok": true}, nil
				case "org.primary":
					d.primary = append(d.primary, p["active"] == true)
					return map[string]any{}, nil
				case "org.deliver":
					trig, _ := p["trigger"].(map[string]any)
					for _, x := range d.triggers {
						if x["id"] == trig["id"] {
							return map[string]any{"accepted": true, "duplicate": true}, nil
						}
					}
					d.triggers = append(d.triggers, trig)
					if d.reply != nil {
						go d.reply(d, trig, fmt.Sprint(p["turn_id"]))
					}
					if hold := d.holdDeliver; hold != nil {
						d.mu.Unlock()
						<-hold
						d.mu.Lock()
					}
					return map[string]any{"accepted": true, "duplicate": false}, nil
				case "org.notify":
					var q struct {
						Item  alcove.InboxItem `json:"item"`
						Issue *orglink.Issue   `json:"issue"`
					}
					if json.Unmarshal(raw, &q) != nil || q.Item.ID == "" {
						return nil, jsonrpc.Errorf(jsonrpc.CodeInvalidParams, "org.notify needs item.id")
					}
					h.mu.Lock()
					h.items[q.Item.ID] = q.Item
					if h.issues == nil {
						h.issues = map[string]*orglink.Issue{}
					}
					h.issues[q.Item.ID] = q.Issue
					h.mu.Unlock()
					return map[string]any{"ok": true}, nil
				case "org.clear":
					keep, _ := p["keep_prefix"].(string)
					h.mu.Lock()
					for id := range h.items {
						if keep == "" || !strings.HasPrefix(id, keep) {
							h.items[id] = alcove.InboxItem{ID: id, Kind: "message", Text: "（组织消息，已随组织数据清除）"}
						}
					}
					h.mu.Unlock()
					return map[string]any{"ok": true}, nil
				}
				return nil, jsonrpc.Errorf(jsonrpc.CodeMethodNotFound, "%s", method)
			}})
			go conn.Serve(context.Background())
		}
	}()
	return d
}

// answer replies to a trigger the way the engine does: channel.send on the
// trigger's channel, then turn done.
func answer(d *fakeDaily, trig map[string]any, turn string) {
	d.mu.Lock()
	c := d.conn
	d.mu.Unlock()
	msg := map[string]any{"id": "out_" + fmt.Sprint(trig["id"]), "channel": trig["channel"], "kind": "reply", "at": "2026-11-01T00:00:01Z", "text": "收到：" + fmt.Sprint(trig["text"])}
	ctx := context.Background()
	if err := c.Call(ctx, "org.send", map[string]any{"message": msg, "turn_id": turn}, nil); err != nil {
		panic(err)
	}
	c.Call(ctx, "org.turn_done", map[string]any{"turn_id": turn}, nil)
}

// click is a click on a card the daily assistant shows (org.action).
func (d *fakeDaily) click(id, action string) error {
	d.mu.Lock()
	c := d.conn
	d.mu.Unlock()
	return c.Call(context.Background(), "org.action", map[string]string{"id": id, "action": action}, nil)
}

// ---------- helpers ----------

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if cond() {
			return
		}
	}
	t.Fatalf("timed out waiting for %s", what)
}

func setup(t *testing.T, cfg Config) (*Core, *fakeCloister, *fakeHost, *fakeDaily) {
	t.Helper()
	fc := newFakeCloister(t)
	h := newFakeHost()
	dir := t.TempDir()
	cfg.DataDir, cfg.LinkFile = filepath.Join(dir, "cloister"), filepath.Join(dir, "bot-org", "org-link.json")
	cfg.Server, cfg.Version = fc.srv.URL, "test"
	cfg.PendingPoll, cfg.LinkPoll = 20*time.Millisecond, 20*time.Millisecond
	cfg.Reconnect, cfg.LinkStartPoll, cfg.ProjectTaskPoll = 20*time.Millisecond, 20*time.Millisecond, 20*time.Millisecond
	d := startFakeDaily(t, cfg.LinkFile, h)
	cfg.OpenURL = func(u string) error { h.mu.Lock(); h.opened = append(h.opened, u); h.mu.Unlock(); return nil }
	c, err := New(cfg, h)
	if err != nil {
		t.Fatal(err)
	}
	c.Start()
	t.Cleanup(c.Close)
	return c, fc, h, d
}

func join(t *testing.T, c *Core, fc *fakeCloister, h *fakeHost) {
	t.Helper()
	ctx := context.Background()
	vals, _ := json.Marshal(map[string]any{"values": map[string]any{"server_url": fc.srv.URL + "/", "device_name": "测试机"}})
	if err := c.UIAction(ctx, SettingsID, "join", vals); err != nil {
		t.Fatal(err)
	}
	// The sign-in page opens in the browser; the settings page has the link
	// and the buttons to open it again or cancel.
	h.mu.Lock()
	opened := append([]string(nil), h.opened...)
	h.mu.Unlock()
	page := fmt.Sprint(c.Page())
	if c.JoinURL() == "" || len(opened) != 1 || opened[0] != c.JoinURL() || !strings.Contains(c.Status(), c.JoinURL()) ||
		!strings.Contains(page, "重新打开登录页") || !strings.Contains(page, "取消加入") {
		t.Fatalf("sign-in: opened %v, status %s, page %s", opened, c.Status(), page)
	}
	// The browser: WeCom's authorize page sends it back to the loopback listener.
	res, err := http.Get(c.JoinURL())
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != 200 {
		t.Fatalf("loopback callback answered %d", res.StatusCode)
	}
}

// ---------- tests ----------

// botRunsOn makes the bot instance of kind ("device" or "cloud") the active
// one in Cloister, as a switch made elsewhere would: Cloister gives a device
// turns only while it runs the bot.
func botRunsOn(t *testing.T, fc *fakeCloister, kind string) {
	t.Helper()
	eventually(t, "device instance registered", func() bool {
		var n int
		fc.with(func() { n = len(fc.instances) })
		return n == 2
	})
	fc.with(func() {
		for _, in := range fc.instances {
			in["state"] = "standby"
			if in["kind"] == kind {
				in["state"] = "active"
			}
		}
	})
}

func TestJoinApproveTurnAndWipe(t *testing.T) {
	c, fc, h, d := setup(t, Config{})
	ctx := context.Background()
	d.reply = answer

	if p := c.Page(); !strings.Contains(fmt.Sprint(p), "join_smart") || !strings.Contains(fmt.Sprint(p), "加入组织") {
		t.Fatalf("page before joining: %v", p)
	}
	join(t, c, fc, h)
	if !strings.Contains(c.Status(), "等待组织管理员批准") {
		t.Fatalf("status after join: %s", c.Status())
	}
	if _, ok := h.item(JoinItemID); ok {
		t.Fatal("joining went to the daily assistant")
	}
	// A second sign-in link use is refused.
	if err := c.finishJoin(ctx, "wecom-code", "x"); err == nil {
		t.Fatal("stale join state accepted")
	}

	// Approval: the pending refresh loop picks it up.
	fc.with(func() { fc.approved = true })
	eventually(t, "policy applied", func() bool { return strings.Contains(h.policy(), `"enabled":true`) })
	var pol map[string]any
	json.Unmarshal([]byte(h.policy()), &pol)
	if snap, _ := pol["_snapshot"].(map[string]any); snap["policy_version"] != float64(1) || snap["org_id"] != "org_t" {
		t.Fatalf("policy written: %s", h.policy())
	}
	// The policy's executors.permission.max is kept for launch hooks (ADR 0018).
	c.mu.Lock()
	permMax := c.st.PermissionMax
	c.mu.Unlock()
	if permMax != "ask" {
		t.Fatalf("permission max %q, want the policy's ask", permMax)
	}
	eventually(t, "device instance registered", func() bool {
		var n int
		fc.with(func() { n = len(fc.instances) })
		return n == 2
	})
	eventually(t, "stream connected", func() bool { return strings.Contains(c.Status(), "已连接") })
	eventually(t, "approval told through the daily assistant", func() bool {
		it, _ := h.item(JoinItemID)
		return strings.Contains(it.Text, "已获组织管理员批准")
	})
	if s := c.Status(); !strings.Contains(s, "张三") || strings.Contains(s, "策略") || strings.Contains(s, "org_t") {
		t.Fatalf("status: %s", c.Status())
	}
	eventually(t, "org link up", func() bool {
		d.mu.Lock()
		defer d.mu.Unlock()
		// The cloud runs the bot: the device is a standby, and daily does
		// not fire the org bot's schedules here.
		return d.hello != nil && len(d.primary) >= 1 && !d.primary[len(d.primary)-1]
	})

	// A bot turn: the trigger reaches daily rewritten; the reply goes back
	// at once without turn_id, then the turn closes with it.
	trig := map[string]any{"id": "trg_1", "source": "client", "threads": []any{map[string]any{"source": "client", "id": "main"}},
		"actor": map[string]any{"source": "client", "id": "u1"}, "human": true, "at": "2026-11-01T00:00:00Z", "text": "你好",
		"channel": map[string]any{"source": "client", "thread": "main", "address": map[string]any{"device": "dev_2"}}, "meta": map[string]any{"client_msg_id": "cm1"}}
	botRunsOn(t, fc, "device")
	fc.push(map[string]any{"type": "bot.turn", "id": "e1", "at": "2026-11-01T00:00:00Z", "turn": map[string]any{"turn_id": "turn_1", "triggers": []any{trig}}})
	eventually(t, "turn closed", func() bool {
		var n int
		fc.with(func() { n = len(fc.outbox) })
		return n == 2
	})
	d.mu.Lock()
	got := d.triggers[0]
	d.mu.Unlock()
	meta := got["meta"].(map[string]any)
	ch := got["channel"].(map[string]any)
	addr := ch["address"].(map[string]any)
	if got["source"] != "org" || meta["cloisterSource"] != "client" || meta["turnId"] != "turn_1" || meta["client_msg_id"] != "cm1" ||
		ch["source"] != "org" || addr["turnId"] != "turn_1" || addr["device"] != "dev_2" || got["threads"].([]any)[0].(map[string]any)["source"] != "org" {
		t.Fatalf("delivered trigger: %v", got)
	}
	fc.with(func() {
		first, second := fc.outbox[0], fc.outbox[1]
		m := first["messages"].([]any)[0].(map[string]any)
		mch := m["channel"].(map[string]any)
		if first["turn_id"] != nil || mch["source"] != "client" || mch["address"].(map[string]any)["turnId"] != nil || mch["address"].(map[string]any)["device"] != "dev_2" {
			t.Errorf("first outbox post: %v", first)
		}
		if second["turn_id"] != "turn_1" || len(second["messages"].([]any)) != 1 {
			t.Errorf("closing outbox post: %v", second)
		}
	})
	// The same turn replayed is not run again.
	fc.push(map[string]any{"type": "bot.turn", "id": "e1", "at": "2026-11-01T00:00:00Z", "turn": map[string]any{"turn_id": "turn_1", "triggers": []any{trig}}})
	// The bot goes back to the cloud (switched elsewhere).
	botRunsOn(t, fc, "cloud")
	fc.push(map[string]any{"type": "bot.instance", "id": "e1b", "at": "2026-11-01T00:00:01Z"})
	eventually(t, "the cloud runs the bot again", func() bool { return c.primary() == "cloud" })

	// A bot message with buttons shows as a card; a click settles it.
	fc.push(map[string]any{"type": "outbox.message", "id": "e2", "at": "2026-11-01T00:00:02Z", "message": map[string]any{
		"id": "out_9", "channel": map[string]any{"source": "client", "thread": "main", "address": map[string]any{}}, "kind": "notice", "at": "2026-11-01T00:00:02Z", "text": "要发吗？",
		"actions": []any{map[string]any{"id": "act_ok", "kind": "confirm", "label": "发送"}, map[string]any{"id": "act_no", "kind": "reject", "label": "不发"}}}})
	eventually(t, "card shown", func() bool { it, ok := h.item("msg-out_9"); return ok && it.Card != nil && len(it.Card.Actions) == 2 })
	if err := d.click("msg-out_9", "act_ok"); err != nil {
		t.Fatal(err)
	}
	if err := d.click(SettingsID, "leave"); err == nil || !c.joined() {
		t.Fatal("org.action reached the settings page")
	}
	fc.with(func() {
		if len(fc.actions) != 1 || fc.actions[0] != "act_ok:out_9:confirm" {
			t.Errorf("actions: %v", fc.actions)
		}
	})
	// The cloud runner's notice about a project Issue names it in meta: daily
	// is told the Issue and its repository, to show it where the Issue's
	// other notices go; one without meta (out_9, an older server) names none.
	fc.push(map[string]any{"type": "outbox.message", "id": "e2r", "at": "2026-11-01T00:00:02Z", "message": map[string]any{
		"id": "retry_iss-1", "channel": map[string]any{"source": "project", "thread": "issue:i1"}, "kind": "notice", "at": "2026-11-01T00:00:02Z",
		"text": "Issue「修复导航栏」方案暂未就绪，稍后重试。", "meta": map[string]any{"issue_id": "i1", "repo": "acme/gxqt-web"}}})
	fc.push(map[string]any{"type": "outbox.message", "id": "e2s", "at": "2026-11-01T00:00:02Z", "message": map[string]any{
		"id": "retry_iss-2", "channel": map[string]any{"source": "project", "thread": "issue:i2"}, "kind": "notice", "at": "2026-11-01T00:00:02Z",
		"text": "Issue「整理文档」方案暂未就绪，稍后重试。", "meta": map[string]any{"issue_id": "i2"}}})
	// The org Index's 已接单 and the server's 请评审 have no meta: the Issue
	// is their thread's, and the acknowledgement says which step it tells,
	// so Alcove notifies of a step once.
	fc.push(map[string]any{"type": "outbox.message", "id": "e2t", "at": "2026-11-01T00:00:02Z", "message": map[string]any{
		"id": "ack_iss-1", "channel": map[string]any{"source": "project", "thread": "issue:i1"}, "kind": "acknowledgement", "at": "2026-11-01T00:00:02Z", "text": "已接单。"}})
	fc.push(map[string]any{"type": "outbox.message", "id": "e2u", "at": "2026-11-01T00:00:02Z", "message": map[string]any{
		"id": "out_project_1", "channel": map[string]any{"source": "client", "thread": "issue:i1"}, "kind": "notice", "at": "2026-11-01T00:00:02Z", "text": "修复导航栏：请评审"}})
	eventually(t, "the Issue's messages shown", func() bool {
		for _, id := range []string{"msg-retry_iss-1", "msg-retry_iss-2", "msg-ack_iss-1", "msg-out_project_1"} {
			if _, ok := h.item(id); !ok {
				return false
			}
		}
		return true
	})
	h.mu.Lock()
	withRepo, noRepo, old := h.issues["msg-retry_iss-1"], h.issues["msg-retry_iss-2"], h.issues["msg-out_9"]
	ack, review := h.issues["msg-ack_iss-1"], h.issues["msg-out_project_1"]
	h.mu.Unlock()
	if ack == nil || *ack != (orglink.Issue{ID: "i1", Step: alcove.IssueAccepted}) || review == nil || *review != (orglink.Issue{ID: "i1"}) {
		t.Fatalf("org.notify issue by thread: 已接单 %+v, 请评审 %+v", ack, review)
	}
	if withRepo == nil || *withRepo != (orglink.Issue{ID: "i1", Repo: "acme/gxqt-web"}) || noRepo == nil || *noRepo != (orglink.Issue{ID: "i2"}) || old != nil {
		t.Fatalf("org.notify issue: with repo %+v, without %+v, no meta %+v", withRepo, noRepo, old)
	}

	// Switching the bot to this device from the settings page: the select's
	// own action, as it is chosen, not 保存.
	vals, _ := json.Marshal(map[string]any{"values": map[string]any{"server_url": fc.srv.URL, "device_name": "测试机", "bot_primary": "device"}})
	if err := c.UIAction(ctx, SettingsID, "bot_primary", vals); err == nil || c.primary() != "cloud" {
		t.Fatalf("missing gateway must preserve cloud primary: %v", err)
	}
	fc.with(func() {
		if len(fc.activated) != 0 {
			t.Error("activated without gateway")
		}
		fc.gatewayURL = fc.srv.URL
	})
	if env, provider := c.botRoute(ctx, map[string]string{}, "test"); provider == nil || env[EnvGatewayURL] != fc.srv.URL {
		t.Fatal("previously incomplete grant did not refresh after gateway activation")
	}

	// 保存 leaves the switch alone; choosing it switches and says so.
	if err := c.UIAction(ctx, SettingsID, "submit", vals); err != nil || c.primary() != "cloud" {
		t.Fatalf("保存 switched the primary: %v %q", err, c.primary())
	}
	if err := c.UIAction(ctx, SettingsID, "bot_primary", vals); err != nil {
		t.Fatal(err)
	}
	fc.with(func() {
		if len(fc.activated) != 1 || fc.activated[0] != "bi_dev_1" {
			t.Errorf("activated %v", fc.activated)
		}
	})
	if c.primary() != "device" {
		t.Fatalf("primary after switch: %q", c.primary())
	}
	if page := fmt.Sprint(c.Page()); !strings.Contains(page, "已切换并保存：主力环境现在是本机") || !strings.Contains(page, "action:bot_primary") {
		t.Fatalf("the page does not show the switch saved: %s", page)
	}
	// The server address cannot change while joined.
	vals, _ = json.Marshal(map[string]any{"values": map[string]any{"server_url": "https://other.example.com"}})
	if err := c.UIAction(ctx, SettingsID, "submit", vals); err == nil {
		t.Fatal("server changed while joined")
	}

	// A policy change is fetched; the stream resumes from the last event.
	fc.with(func() { fc.policyV = 2 })
	fc.push(map[string]any{"type": "policy.updated", "id": "e3", "at": "2026-11-01T00:00:03Z", "policy_version": 2})
	eventually(t, "policy v2", func() bool { return strings.Contains(h.policy(), `"enabled":false`) })
	fc.endStream()
	eventually(t, "stream resumed", func() bool {
		var last []string
		fc.with(func() { last = fc.lastEvent })
		return len(last) == 2 && last[1] == "e3"
	})
	d.mu.Lock()
	if len(d.triggers) != 1 {
		t.Errorf("triggers delivered: %d", len(d.triggers))
	}
	d.mu.Unlock()

	// Remote wipe: the org data goes, the page offers joining again.
	fc.push(map[string]any{"type": "wipe", "id": "e4", "at": "2026-11-01T00:00:04Z"})
	eventually(t, "wiped", func() bool { return h.policy() == "null" && strings.Contains(c.Status(), "未加入组织") })
	eventually(t, "org card replaced after wipe", func() bool { it, _ := h.item("msg-out_9"); return it.Card == nil && it.Kind == "message" })
	// The membership is forgotten: no org or device ids, no refresh_token
	// of a membership. The one thing kept is what fetching the departure
	// export needs (export.go): the last refresh token, once, under
	// "exports", until Cloister hands the export over or has none.
	b, _ := os.ReadFile(filepath.Join(c.cfg.DataDir, StateFile))
	if strings.Contains(string(b), `"refresh_token"`) || strings.Contains(string(b), "org_t") || strings.Contains(string(b), "dev_1") || !strings.Contains(string(b), "测试机") ||
		strings.Count(string(b), "rt-") != 1 || len(pending(c)) != 1 {
		t.Fatalf("state after wipe: %s", b)
	}
	if fi, _ := os.Stat(filepath.Join(c.cfg.DataDir, StateFile)); fi.Mode().Perm() != 0o600 {
		t.Fatalf("state file mode %v", fi.Mode())
	}
}

// Daily may report a turn done before cloister has counted the delivery of
// its last trigger (the org.deliver answer and org.turn_done are handled on
// different goroutines): the turn still closes at once, not on the timeout.
func TestTurnDoneBeforeDeliveryCounted(t *testing.T) {
	c, fc, h, d := setup(t, Config{})
	hold := make(chan struct{})
	d.holdDeliver = hold
	d.reply = func(d *fakeDaily, trig map[string]any, turn string) {
		defer close(hold)
		answer(d, trig, turn)
	}
	fc.with(func() { fc.approved = true })
	join(t, c, fc, h)
	eventually(t, "stream connected", func() bool { return strings.Contains(c.Status(), "已连接") })
	trig := map[string]any{"id": "trg_e", "source": "client", "threads": []any{map[string]any{"source": "client", "id": "main"}},
		"actor": map[string]any{"source": "client", "id": "u1"}, "human": true, "at": "2026-11-01T00:00:00Z", "text": "早", "meta": map[string]any{}}
	botRunsOn(t, fc, "device")
	fc.push(map[string]any{"type": "bot.turn", "id": "e1", "at": "2026-11-01T00:00:00Z", "turn": map[string]any{"turn_id": "turn_e", "triggers": []any{trig}}})
	eventually(t, "turn closed", func() bool {
		var ok bool
		fc.with(func() { ok = len(fc.outbox) == 2 && fc.outbox[1]["turn_id"] == "turn_e" })
		return ok
	})
	eventually(t, "turn forgotten", func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		return len(c.st.Turns) == 0 && contains(c.st.Closed, "turn_e")
	})
}

// A turn daily never reports done is closed after the timeout, with what
// it sent; a revoked device is wiped on its next refresh.
func TestTurnTimeoutAndRevoke(t *testing.T) {
	c, fc, h, d := setup(t, Config{TurnTimeout: 300 * time.Millisecond})
	d.reply = func(d *fakeDaily, trig map[string]any, turn string) {
		d.mu.Lock()
		conn := d.conn
		d.mu.Unlock()
		msg := map[string]any{"id": "out_x", "channel": trig["channel"], "kind": "reply", "at": "2026-11-01T00:00:01Z", "text": "嗯"}
		conn.Call(context.Background(), "org.send", map[string]any{"message": msg, "turn_id": turn}, nil)
	}
	fc.with(func() { fc.approved = true })
	join(t, c, fc, h)
	eventually(t, "stream connected", func() bool { return strings.Contains(c.Status(), "已连接") })
	trig := map[string]any{"id": "trg_w", "source": "wecom", "threads": []any{map[string]any{"source": "wecom", "id": "u1"}},
		"actor": map[string]any{"source": "wecom", "id": "u1"}, "human": true, "at": "2026-11-01T00:00:00Z", "text": "在吗", "meta": map[string]any{}}
	botRunsOn(t, fc, "device")
	fc.push(map[string]any{"type": "bot.turn", "id": "e1", "at": "2026-11-01T00:00:00Z", "turn": map[string]any{"turn_id": "turn_w", "triggers": []any{trig}}})
	eventually(t, "turn closed by timeout", func() bool {
		var ok bool
		fc.with(func() { ok = len(fc.outbox) == 2 && fc.outbox[1]["turn_id"] == "turn_w" })
		return ok
	})
	d.mu.Lock()
	got := d.triggers[0]
	d.mu.Unlock()
	if got["source"] != "wecom" || got["channel"].(map[string]any)["source"] != "wecom" {
		t.Fatalf("wecom trigger: %v", got)
	}
	fc.with(func() {
		m := fc.outbox[0]["messages"].([]any)[0].(map[string]any)
		if m["channel"].(map[string]any)["source"] != "wecom" {
			t.Errorf("reply channel: %v", m)
		}
	})

	// Revoked: the next call refreshes, gets 401 revoked, and wipes.
	fc.with(func() { fc.revoked = true })
	fc.endStream()
	eventually(t, "wiped", func() bool { return h.policy() == "null" })
	// The notice reaches the daily assistant through the queue.
	eventually(t, "revoke notice", func() bool {
		h.mu.Lock()
		defer h.mu.Unlock()
		for _, it := range h.items {
			if strings.Contains(it.Text, "撤销") {
				return true
			}
		}
		return false
	})
}

// Leaving revokes the device in Cloister and wipes local data.
func TestLeave(t *testing.T) {
	c, fc, h, _ := setup(t, Config{})
	fc.with(func() { fc.approved = true })
	join(t, c, fc, h)
	eventually(t, "policy applied", func() bool { return h.policy() != "" })
	if err := c.UIAction(context.Background(), SettingsID, "leave", nil); err != nil {
		t.Fatal(err)
	}
	fc.with(func() {
		if !fc.left {
			t.Error("leave not sent")
		}
	})
	if h.policy() != "null" || c.joined() {
		t.Fatalf("after leave: policy %s joined %v", h.policy(), c.joined())
	} // Deep links are routed by path.
	if err := c.DeepLink(context.Background(), "alcove://plugin/@precinct/cloister/join?code=x&state=bad"); err == nil || !strings.Contains(err.Error(), "登录链接已失效") {
		t.Fatalf("join link: %v", err)
	}
	if err := c.DeepLink(context.Background(), "alcove://plugin/@precinct/cloister/nope"); err == nil || !strings.Contains(err.Error(), "unknown cloister link") {
		t.Fatalf("unknown link: %v", err)
	}
}

func TestRestoreMessageAndRewrite(t *testing.T) {
	rt, err := rewriteTrigger(json.RawMessage(`{"id":"t","source":"delivery","threads":[{"source":"delivery","id":"d1"}],"actor":{"source":"x","id":"y"},"human":true,"at":"2026-11-01T00:00:00Z","text":"hi","meta":{}}`), "turn_9")
	if err != nil {
		t.Fatal(err)
	}
	var tr map[string]any
	json.Unmarshal(rt, &tr)
	ch := tr["channel"].(map[string]any)
	if tr["source"] != "org" || ch["source"] != "org" || ch["thread"] != "d1" || ch["address"].(map[string]any)["cloisterSource"] != "delivery" {
		t.Fatalf("rewritten: %s", rt)
	}
	msg, _ := json.Marshal(map[string]any{"id": "m1", "channel": ch, "text": "ok", "kind": "reply", "at": "2026-11-01T00:00:00Z"})
	back, turn, err := restoreMessage(msg)
	if err != nil || turn != "turn_9" {
		t.Fatal(turn, err)
	}
	if !strings.Contains(string(back), `"source":"delivery"`) || strings.Contains(string(back), "turnId") || strings.Contains(string(back), "cloisterSource") {
		t.Fatalf("restored: %s", back)
	}
}

// At startup only folders a wipe recorded are deleted; a workspace that is
// attached but was never recorded (marking interrupted) is only detached.
func TestStartupAttachedLeftovers(t *testing.T) {
	c, _, h, _ := setup(t, Config{})
	base := t.TempDir()
	wiped, stray := filepath.Join(base, "wiped"), filepath.Join(base, "stray")
	for _, d := range []string{wiped, stray} {
		os.MkdirAll(d, 0o755)
		os.WriteFile(filepath.Join(d, "a.md"), []byte("x"), 0o644)
	}
	h.mu.Lock()
	h.ws = []alcove.Workspace{{ID: "w1", Dir: wiped, Owner: PluginName}, {ID: "w2", Dir: stray, Owner: PluginName}}
	h.mu.Unlock()
	c.mu.Lock()
	c.st.Deleting = map[string]string{"w1": wiped}
	c.mu.Unlock()
	c.loadWorkspaces(context.Background())
	eventually(t, "both detached", func() bool { return h.owner("w1") == "" && h.owner("w2") == "" })
	if _, err := os.Stat(wiped); !os.IsNotExist(err) {
		t.Fatalf("the recorded folder was not deleted: %v", err)
	}
	if _, err := os.Stat(filepath.Join(stray, "a.md")); err != nil {
		t.Fatalf("the unrecorded folder was touched: %v", err)
	}
	eventually(t, "the deletion record cleared", func() bool { c.mu.Lock(); defer c.mu.Unlock(); return len(c.st.Deleting) == 0 })
}

func (h *fakeHost) SessionPrompt(_ context.Context, ws, session, text string) (string, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.prompts = append(h.prompts, ws+"|"+session+"|"+text)
	if h.onPrompt != nil {
		h.onPrompt(ws, session)
	}
	return "msg", nil
}

func (h *fakeHost) TaskStart(_ context.Context, req alcove.TaskRequest) (alcove.TaskStart, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.starts = append(h.starts, req)
	if h.startAnswer != nil {
		return h.startAnswer(req), nil
	}
	return alcove.TaskStart{Accepted: true, WorkspaceID: req.WorkspaceID, SessionID: "task-" + req.ID}, nil
}

func (h *fakeHost) SessionCancel(_ context.Context, ws, session string) (bool, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.cancels = append(h.cancels, ws+"|"+session)
	return true, nil
}

// Two refreshes of the settings page that overlap: the host must end up with
// the later state. Each refresh builds its page and then sends it; when the
// older page is the slower one to arrive, it would otherwise replace the
// newer one and the page would stay behind (the user starts a join and the
// page still says "not joined").
func TestPageUpdatesArriveInOrder(t *testing.T) {
	c, _, h, _ := setup(t, Config{})
	entered, release := make(chan struct{}), make(chan struct{})
	// Only the first update to arrive is held up; a sync.Once would make the
	// second wait for it too, which is the ordering under test.
	var held atomic.Bool
	h.mu.Lock()
	h.onUIUpdate = func() {
		if held.CompareAndSwap(false, true) {
			close(entered)
			<-release
		}
	}
	h.mu.Unlock()
	var wg sync.WaitGroup
	wg.Add(2)
	// The page as it is now (not joined), held up on its way to the host.
	go func() { defer wg.Done(); c.refreshUI() }()
	<-entered
	c.mu.Lock()
	c.join = &joinFlow{state: "s", url: "https://sign-in.example/page"}
	c.mu.Unlock()
	// The page after the change. Without ordering it overtakes the older one.
	sent := make(chan struct{})
	go func() { defer wg.Done(); c.refreshUI(); close(sent) }()
	select {
	case <-sent:
	case <-time.After(300 * time.Millisecond):
	}
	close(release)
	wg.Wait()
	h.mu.Lock()
	page, _ := json.Marshal(h.page)
	h.mu.Unlock()
	c.mu.Lock()
	c.join = nil
	c.mu.Unlock()
	if !strings.Contains(string(page), "sign-in.example") {
		t.Fatalf("the host was left with the older page: %.300s", page)
	}
}

// A runtime keeps the access it was started with: it reads the launch hook's
// answer once. So when the workspace lease moves, to a cloud task or another
// device or back, the plugin has Alcove stop the runtime (workspace.attach
// does), and the next start asks the hook again. Without that, a runtime
// already open goes on writing to a folder someone else now holds.
func TestRuntimeRestartsWhenTheLeaseMoves(t *testing.T) {
	c, _, h, _ := setup(t, Config{})
	const ws, cloud = "wA", "ws_cloud"
	dir := t.TempDir()
	// Alcove lists the workspace, as this plugin's: otherwise the plugin
	// takes it for one the user removed.
	h.mu.Lock()
	h.ws = append(h.ws, alcove.Workspace{ID: ws, Name: "项目", Dir: dir, Owner: PluginName})
	h.mu.Unlock()
	c.WorkspaceEvent("created", alcove.Workspace{ID: ws, Name: "项目", Dir: dir, Owner: PluginName})
	c.mu.Lock()
	c.st.DeviceState, c.st.DeviceID, c.st.OrgID = "approved", "dev_me", "org_t"
	c.st.Workspaces = map[string]*OrgWS{ws: {AlcoveID: ws, CloudID: cloud, Name: "项目", Dir: dir, DataClass: "internal", LeaseToken: "lease-1",
		Holder: cloister.Holder{Kind: "device", ID: "dev_me"}}}
	c.gw = map[string]cloister.GatewayGrant{}
	c.gw[cloud] = cloister.GatewayGrant{GatewayToken: "gwt", GatewayURL: "http://gateway.example", ExpiresAt: time.Now().Add(time.Hour), WorkspaceID: cloud, DataClass: "internal"}
	c.mu.Unlock()
	restarts := func() int {
		h.mu.Lock()
		defer h.mu.Unlock()
		n := 0
		for _, id := range h.attaches {
			if id == ws {
				n++
			}
		}
		return n
	}
	lease := func(holder cloister.Holder, token string) *cloister.Lease {
		return &cloister.Lease{Resource: "workspace:" + cloud, State: "held", Holder: holder, LeaseToken: token}
	}
	other, me := cloister.Holder{Kind: "device", ID: "dev_other"}, cloister.Holder{Kind: "device", ID: "dev_me"}

	// Nothing was started yet: a lease that moves has no runtime to stop.
	c.leaseChanged(lease(other, ""))
	if n := restarts(); n != 0 {
		t.Fatalf("no runtime was started, yet the workspace was restarted %d time(s)", n)
	}
	// Back to holding it, set directly: through leaseChanged the plugin
	// would also start pulling from the cloud, which this test has none of.
	c.mu.Lock()
	c.st.Workspaces[ws].LeaseToken, c.st.Workspaces[ws].Holder = "lease-2", me
	c.mu.Unlock()

	// Started while this device holds the lease: writable.
	env, prov := c.LaunchHook(context.Background(), ws)
	if prov == nil || env[EnvReadOnly] != "" || env[EnvPermissionMode] != "" {
		t.Fatalf("holding the lease: provider %v env %v", prov, env)
	}
	// A policy's executors.permission.max goes to Alcove with each launch (ADR 0018).
	c.mu.Lock()
	c.st.PermissionMax = "ask"
	c.mu.Unlock()
	if env, _ := c.LaunchHook(context.Background(), ws); env[EnvPermissionMax] != "ask" {
		t.Fatalf("PRECINCT_PERMISSION_MAX %q, want ask", env[EnvPermissionMax])
	}
	base := restarts()
	// Another device takes it: the runtime is stopped, and the next start is read-only.
	c.leaseChanged(lease(other, ""))
	eventually(t, "the runtime is restarted when the lease goes elsewhere", func() bool { return restarts() == base+1 })
	env, prov = c.LaunchHook(context.Background(), ws)
	if prov == nil || env[EnvReadOnly] != "1" || env[EnvPermissionMode] != "read-only" {
		t.Fatalf("lease held elsewhere: provider %v env %v", prov, env)
	}
	// The same news again changes nothing.
	c.leaseChanged(lease(other, ""))
	time.Sleep(100 * time.Millisecond)
	if n := restarts(); n != base+1 {
		t.Fatalf("an unchanged lease restarted the runtime (%d restarts, want %d)", n, base+1)
	}
	// It comes back: stopped again, so that the next start may write. While
	// Alcove is still stopping the runtime the page must not say "writable",
	// whoever refreshes it: a message sent on seeing that would be lost.
	stopping, stopped := make(chan struct{}), make(chan struct{})
	h.mu.Lock()
	h.onAttach = func() { close(stopping); <-stopped }
	h.mu.Unlock()
	pageSays := func(sub string) bool {
		h.mu.Lock()
		defer h.mu.Unlock()
		b, _ := json.Marshal(h.page)
		return strings.Contains(string(b), sub)
	}
	back := make(chan struct{})
	go func() { c.leaseChanged(lease(me, "lease-3")); close(back) }()
	<-stopping
	c.refreshUI() // someone else's refresh, in the middle of the restart
	if pageSays("本机持有写入权") || !pageSays("正在重启本机运行时") {
		t.Fatal("the page calls the workspace writable while its runtime is still being stopped")
	}
	h.mu.Lock()
	h.onAttach = nil
	h.mu.Unlock()
	close(stopped)
	<-back
	eventually(t, "the runtime is restarted when the lease comes back", func() bool { return restarts() == base+2 })
	eventually(t, "the page says writable once the restart is over", func() bool { return pageSays("本机持有写入权") })
	env, _ = c.LaunchHook(context.Background(), ws)
	if env[EnvReadOnly] != "" || env[EnvPermissionMode] != "" {
		t.Fatalf("lease back: env %v", env)
	}
	// Getting the lease back also starts a pull, in the background, which
	// fails here (no cloud) and records that on the workspace. Wait for it:
	// it writes the state file, and the test's folder is about to go.
	eventually(t, "the background pull is over", func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.st.Workspaces[ws].Err != ""
	})
}

// Alcove can fail to stop the runtime (busy, restarting, a timeout). The
// lease has moved all the same: a restart that failed is not a restart that
// happened, and is tried again until it goes through. Otherwise the runtime
// started as writable keeps writing to a workspace someone else holds, and
// nothing ever stops it.
func TestRuntimeRestartIsRetried(t *testing.T) {
	c, _, h, _ := setup(t, Config{RestartRetry: 20 * time.Millisecond})
	const ws, cloud = "wA", "ws_cloud"
	dir := t.TempDir()
	h.mu.Lock()
	h.ws = append(h.ws, alcove.Workspace{ID: ws, Name: "项目", Dir: dir, Owner: PluginName})
	h.mu.Unlock()
	c.WorkspaceEvent("created", alcove.Workspace{ID: ws, Name: "项目", Dir: dir, Owner: PluginName})
	c.mu.Lock()
	c.st.DeviceState, c.st.DeviceID, c.st.OrgID = "approved", "dev_me", "org_t"
	c.st.Workspaces = map[string]*OrgWS{ws: {AlcoveID: ws, CloudID: cloud, Name: "项目", Dir: dir, DataClass: "internal", LeaseToken: "lease-1",
		Holder: cloister.Holder{Kind: "device", ID: "dev_me"}}}
	c.gw = map[string]cloister.GatewayGrant{cloud: {GatewayToken: "gwt", GatewayURL: "http://gateway.example", ExpiresAt: time.Now().Add(time.Hour), WorkspaceID: cloud, DataClass: "internal"}}
	c.mu.Unlock()
	if env, _ := c.LaunchHook(context.Background(), ws); env[EnvReadOnly] != "" {
		t.Fatalf("holding the lease: env %v", env)
	}
	count := func() (stopped, tries int) {
		h.mu.Lock()
		defer h.mu.Unlock()
		return len(h.attaches), h.attachTries
	}
	base, _ := count()
	h.mu.Lock()
	h.failAttach = 2
	h.mu.Unlock()
	c.leaseChanged(&cloister.Lease{Resource: "workspace:" + cloud, State: "held", Holder: cloister.Holder{Kind: "device", ID: "dev_other"}})
	eventually(t, "the restart is tried again until Alcove stops the runtime", func() bool {
		stopped, _ := count()
		return stopped == base+1
	})
	// Once it went through there is nothing left to retry.
	_, tries := count()
	time.Sleep(150 * time.Millisecond)
	if _, later := count(); later != tries {
		t.Fatalf("the restart was tried %d more time(s) after it had gone through", later-tries)
	}
}

// A runtime started while Alcove is still stopping the previous one asked the
// launch hook afresh, so the restart leaves it alone. But the lease can move
// again before that restart is over, and that news is not acted on while a
// restart is under way. When the restart completes, the runtime it left
// alone is checked against the lease as it is by then, and stopped too if it
// no longer fits. Otherwise it keeps write access to a workspace someone
// else holds, with nothing left to stop it.
func TestRuntimeStartedDuringARestartIsStoppedToo(t *testing.T) {
	c, _, h, _ := setup(t, Config{})
	const ws, cloud = "wA", "ws_cloud"
	dir := t.TempDir()
	h.mu.Lock()
	h.ws = append(h.ws, alcove.Workspace{ID: ws, Name: "项目", Dir: dir, Owner: PluginName})
	h.mu.Unlock()
	c.WorkspaceEvent("created", alcove.Workspace{ID: ws, Name: "项目", Dir: dir, Owner: PluginName})
	other, me := cloister.Holder{Kind: "device", ID: "dev_other"}, cloister.Holder{Kind: "device", ID: "dev_me"}
	c.mu.Lock()
	c.st.DeviceState, c.st.DeviceID, c.st.OrgID = "approved", "dev_me", "org_t"
	c.st.Workspaces = map[string]*OrgWS{ws: {AlcoveID: ws, CloudID: cloud, Name: "项目", Dir: dir, DataClass: "internal", Holder: other}}
	c.gw = map[string]cloister.GatewayGrant{cloud: {GatewayToken: "gwt", GatewayURL: "http://gateway.example", ExpiresAt: time.Now().Add(time.Hour), WorkspaceID: cloud, DataClass: "internal"}}
	c.mu.Unlock()
	lease := func(holder cloister.Holder, token string) *cloister.Lease {
		return &cloister.Lease{Resource: "workspace:" + cloud, State: "held", Holder: holder, LeaseToken: token}
	}
	stops := func() int {
		h.mu.Lock()
		defer h.mu.Unlock()
		return len(h.attaches)
	}
	// Started while another device holds the workspace: read-only.
	if env, _ := c.LaunchHook(context.Background(), ws); env[EnvReadOnly] != "1" {
		t.Fatalf("held elsewhere: env %v", env)
	}
	base := stops()
	// The lease comes back; Alcove takes its time stopping that runtime.
	stopping, release := make(chan struct{}), make(chan struct{})
	var held atomic.Bool
	h.mu.Lock()
	h.onAttach = func() {
		if held.CompareAndSwap(false, true) {
			close(stopping)
			<-release
		}
	}
	h.mu.Unlock()
	back := make(chan struct{})
	go func() { c.leaseChanged(lease(me, "lease-2")); close(back) }()
	<-stopping
	// Meanwhile a message starts a new runtime, writable, ...
	if env, _ := c.LaunchHook(context.Background(), ws); env[EnvReadOnly] != "" {
		t.Fatalf("lease back: env %v", env)
	}
	// ... and the lease goes elsewhere again, before the restart is over.
	c.leaseChanged(lease(other, ""))
	close(release)
	<-back
	eventually(t, "the runtime started during the restart is stopped as well", func() bool { return stops() == base+2 })
	// The pull that getting the lease back set off fails here (no cloud)
	// and writes that to the state file: wait for it before the folder goes.
	eventually(t, "the background pull is over", func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.st.Workspaces[ws].Err != ""
	})
}

func TestWorkspaceGatewayAfterJoin(t *testing.T) {
	c, fc, h, _ := setup(t, Config{})
	fc.with(func() { fc.approved = true })
	join(t, c, fc, h)
	const id = "org-gateway-qa"
	c.mu.Lock()
	if c.st.Workspaces == nil {
		c.st.Workspaces = map[string]*OrgWS{}
	}
	c.st.Workspaces[id] = &OrgWS{AlcoveID: id, CloudID: "ws_gw", Dir: t.TempDir(), DataClass: "internal"}
	c.mu.Unlock()
	ctx := context.Background()
	if env, p := c.LaunchHook(ctx, id); p != nil || env[EnvBlocked] == "" || env[EnvGatewayTok] != "" {
		t.Fatal("missing gateway must block launch")
	}
	fc.with(func() { fc.gatewayURL = fc.srv.URL })
	if env, p := c.LaunchHook(ctx, id); p == nil || p.Route != GatewayRoute || env[EnvGatewayURL] != fc.srv.URL || env[EnvGatewayTok] != "test" {
		t.Fatal("gateway not picked up on next launch")
	}
}

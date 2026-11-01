package host

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/yiyiSmallti/precinct-dovetail/sdk/alcove-plugin-go/jsonrpc"
)

// fakeCloister is the cloister end of the org link.
type fakeCloister struct {
	conn *jsonrpc.Conn
	nc   net.Conn
	mu   sync.Mutex
	sent []map[string]any
	done []string
}

func (f *fakeCloister) Notify(string, json.RawMessage) {}

func (f *fakeCloister) Request(_ context.Context, method string, raw json.RawMessage) (any, error) {
	var q map[string]any
	json.Unmarshal(raw, &q)
	f.mu.Lock()
	defer f.mu.Unlock()
	switch method {
	case "org.send":
		f.sent = append(f.sent, q)
		return map[string]string{"status": "sent"}, nil
	case "org.turn_done":
		f.done = append(f.done, q["turn_id"].(string))
		return map[string]bool{"ok": true}, nil
	}
	return nil, jsonrpc.Errorf(jsonrpc.CodeMethodNotFound, "%s", method)
}

func (f *fakeCloister) call(t *testing.T, method string, params, out any) error {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return f.conn.Call(ctx, method, params, out)
}

func newOrgHost(t *testing.T, post func(Item) error) *Host {
	t.Helper()
	dir := t.TempDir()
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	oln, _ := net.Listen("tcp", "127.0.0.1:0")
	h, err := New(Config{BotDir: dir, Listener: ln, Endpoint: ln.Addr().String(),
		OrgListener: oln, OrgEndpoint: oln.Addr().String(),
		Launch: func(context.Context, map[string]string) error { return errors.New("no engine in this test") },
		Post:   func(_ context.Context, it Item) error { return post(it) }})
	if err != nil {
		t.Fatal(err)
	}
	h.Start()
	t.Cleanup(h.Close)
	return h
}

// dialOrg reads the rendezvous file and opens the link with its token.
func dialOrg(t *testing.T, h *Host, token string) (*fakeCloister, error) {
	t.Helper()
	var link struct{ Protocol, Endpoint, Token string }
	b, err := os.ReadFile(filepath.Join(h.cfg.BotDir, OrgLinkFile))
	if err != nil {
		t.Fatal(err)
	}
	json.Unmarshal(b, &link)
	if token == "" {
		token = link.Token
	}
	nc, err := net.Dial("tcp", link.Endpoint)
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeCloister{nc: nc}
	f.conn = jsonrpc.New(nc, nc, f)
	go f.conn.Serve(context.Background())
	t.Cleanup(func() { nc.Close() })
	return f, f.call(t, "org.hello", map[string]string{"protocol": link.Protocol, "token": token}, nil)
}

func TestOrgLinkHandshake(t *testing.T) {
	h := newOrgHost(t, func(Item) error { return nil })
	fi, err := os.Stat(filepath.Join(h.cfg.BotDir, OrgLinkFile))
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm()&0o077 != 0 && os.PathSeparator == '/' {
		t.Fatalf("rendezvous file mode %v, want 0600", fi.Mode().Perm())
	}
	if _, err := dialOrg(t, h, "wrong"); !jsonrpc.IsCode(err, CodeUnauthorized) {
		t.Fatalf("wrong token: %v", err)
	}
	f, err := dialOrg(t, h, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.call(t, "org.deliver", map[string]any{"trigger": map[string]any{"id": "x", "source": "chat"}, "turn_id": "t"}, nil); !jsonrpc.IsCode(err, jsonrpc.CodeInvalidParams) {
		t.Fatalf("chat trigger over the org link: %v", err)
	}
}

func TestOrgDeliverStoredOnce(t *testing.T) {
	h := newOrgHost(t, func(Item) error { return nil })
	f, err := dialOrg(t, h, "")
	if err != nil {
		t.Fatal(err)
	}
	tr := map[string]any{"id": "org-1", "source": "org", "threads": []any{map[string]string{"source": "org", "id": "g"}},
		"actor": map[string]string{"source": "org", "id": "u1"}, "human": true, "at": time.Now().UTC().Format(time.RFC3339), "text": "hi", "meta": map[string]any{}}
	for i, want := range []bool{false, true} {
		var res struct{ Accepted, Duplicate bool }
		if err := f.call(t, "org.deliver", map[string]any{"trigger": tr, "turn_id": "turn-1"}, &res); err != nil {
			t.Fatal(err)
		}
		if !res.Accepted || res.Duplicate != want {
			t.Fatalf("delivery %d: %+v", i, res)
		}
	}
	st, _ := loadState(h.cfg.BotDir)
	if len(st.Backlog) != 1 || st.Backlog[0].Meta["turnId"] != "turn-1" || st.OrgTurns["turn-1"].Pending != 1 {
		t.Fatalf("stored %+v / %+v", st.Backlog, st.OrgTurns)
	}
	// The engine stores it and goes quiet: the turn is reported done.
	h.mu.Lock()
	h.dropHeadLocked("source.deliver", "org-1", Fired{})
	// A reply still in the engine's Outbox keeps the turn open.
	h.orgQuietLocked(1)
	if h.st.OrgTurns["turn-1"].Done {
		h.mu.Unlock()
		t.Fatal("turn done while its reply is pending")
	}
	h.orgQuietLocked(0)
	h.mu.Unlock()
	h.poke()
	if err := waitUntil(func() bool { f.mu.Lock(); defer f.mu.Unlock(); return len(f.done) == 1 && f.done[0] == "turn-1" }); err != nil {
		t.Fatal("org.turn_done not sent")
	}
	if err := waitUntil(func() bool { h.mu.Lock(); defer h.mu.Unlock(); return len(h.st.OrgTurns) == 0 }); err != nil {
		t.Fatal("finished turn kept")
	}
}

func TestOrgSendRoutesByChannel(t *testing.T) {
	var shown []string
	var mu sync.Mutex
	h := newOrgHost(t, func(it Item) error { mu.Lock(); shown = append(shown, it.ID); mu.Unlock(); return nil })
	orgMsg := OutboxMessage{ID: "m1", Text: "收到", Kind: "reply", At: time.Now().UTC().Format(time.RFC3339),
		Channel: json.RawMessage(`{"source":"org","thread":"g","address":{"turnId":"turn-9"}}`)}
	if _, err := h.send(context.Background(), orgMsg); !jsonrpc.IsCode(err, CodeRetryLater) {
		t.Fatalf("org message without a link: %v", err)
	}
	f, err := dialOrg(t, h, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.send(context.Background(), orgMsg); err != nil {
		t.Fatal(err)
	}
	chat := OutboxMessage{ID: "m2", Text: "hi", Kind: "reply", At: orgMsg.At, Channel: json.RawMessage(`{"source":"chat","thread":"main","address":{}}`)}
	if _, err := h.send(context.Background(), chat); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	mu.Lock()
	defer mu.Unlock()
	if len(f.sent) != 1 || f.sent[0]["turn_id"] != "turn-9" || len(shown) != 1 || shown[0] != "m2" {
		t.Fatalf("org got %v, view got %v", f.sent, shown)
	}
}

// While the lease is elsewhere the cloud fires; org.fired keeps this device
// from firing the same occurrence once the lease comes back.
func TestOrgLeaseGatesReminders(t *testing.T) {
	var mu sync.Mutex
	var shown []string
	h := newOrgHost(t, func(it Item) error { mu.Lock(); shown = append(shown, it.Text); mu.Unlock(); return nil })
	f, err := dialOrg(t, h, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.call(t, "org.primary", map[string]bool{"active": false}, nil); err != nil {
		t.Fatal(err)
	}
	at := time.Now().Add(-time.Second).UTC().Format(time.RFC3339Nano)
	h.mu.Lock()
	for _, id := range []string{"cloud-fired", "missed"} {
		h.st.Schedules[id] = Schedule{ID: id, At: at, Timezone: "UTC", Action: ScheduleAction{Kind: "notify", Text: id}}
	}
	h.mu.Unlock()
	h.poke()
	time.Sleep(200 * time.Millisecond)
	mu.Lock()
	if len(shown) != 0 {
		t.Fatalf("fired while the lease is elsewhere: %v", shown)
	}
	mu.Unlock()
	if err := f.call(t, "org.fired", map[string]string{"id": "cloud-fired", "at": at}, nil); err != nil {
		t.Fatal(err)
	}
	if err := f.call(t, "org.primary", map[string]bool{"active": true}, nil); err != nil {
		t.Fatal(err)
	}
	if err := waitUntil(func() bool { mu.Lock(); defer mu.Unlock(); return len(shown) == 1 }); err != nil {
		t.Fatal("missed reminder not fired after takeover")
	}
	time.Sleep(200 * time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	if len(shown) != 1 || shown[0] != "⏰ missed" {
		t.Fatalf("shown %v, want only the one the cloud did not fire", shown)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.st.Fired) != 2 {
		t.Fatalf("engine should hear about both occurrences, fired=%v", h.st.Fired)
	}
}

// An occurrence that could not be stored is not acknowledged, and the retry is taken.
func TestOrgFiredNotAcknowledgedUnlessStored(t *testing.T) {
	h := newOrgHost(t, func(Item) error { return nil })
	f, err := dialOrg(t, h, "")
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano)
	h.mu.Lock()
	h.st.Schedules["s1"] = Schedule{ID: "s1", At: at, Timezone: "UTC", Action: ScheduleAction{Kind: "notify", Text: "x"}}
	h.mu.Unlock()
	blocker := filepath.Join(h.cfg.BotDir, StateFile+".tmp")
	os.Mkdir(blocker, 0o700)
	if err := f.call(t, "org.fired", map[string]string{"id": "s1", "at": at}, nil); !jsonrpc.IsCode(err, CodeRetryLater) {
		t.Fatalf("unstored occurrence: %v", err)
	}
	h.mu.Lock()
	_, kept := h.st.Schedules["s1"]
	fired := len(h.st.Fired)
	h.mu.Unlock()
	if !kept || fired != 0 {
		t.Fatalf("failed org.fired left schedule=%v fired=%d", kept, fired)
	}
	os.Remove(blocker)
	if err := f.call(t, "org.fired", map[string]string{"id": "s1", "at": at}, nil); err != nil {
		t.Fatal(err)
	}
	st, _ := loadState(h.cfg.BotDir)
	if _, ok := st.Schedules["s1"]; ok || len(st.Fired) != 1 || len(st.Ledger) != 1 {
		t.Fatalf("stored %+v", st)
	}
}

// Replies left in the engine's Outbox start the engine again once cloister is back.
func TestOrgPendingRepliesRestartEngine(t *testing.T) {
	launched := make(chan struct{}, 4)
	dir := t.TempDir()
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	oln, _ := net.Listen("tcp", "127.0.0.1:0")
	h, err := New(Config{BotDir: dir, Listener: ln, Endpoint: ln.Addr().String(), OrgListener: oln, OrgEndpoint: oln.Addr().String(),
		Launch: func(context.Context, map[string]string) error { launched <- struct{}{}; return nil },
		Post:   func(context.Context, Item) error { return nil }})
	if err != nil {
		t.Fatal(err)
	}
	h.mu.Lock()
	// No open turn: a timed task's reply is retried all the same.
	h.orgQuietLocked(2)
	h.notBefore = time.Time{}
	pending := h.st.OrgReplyPending
	h.mu.Unlock()
	if !pending {
		t.Fatal("pending replies not recorded")
	}
	h.Start()
	t.Cleanup(h.Close)
	select {
	case <-launched:
		t.Fatal("started without the org link")
	case <-time.After(200 * time.Millisecond):
	}
	if _, err := dialOrg(t, h, ""); err != nil {
		t.Fatal(err)
	}
	select {
	case <-launched:
	case <-time.After(5 * time.Second):
		t.Fatal("engine not started to send the pending replies")
	}
}

// A reminder asked for in an org conversation goes back there, never to the personal view.
func TestOrgReminderGoesToOrg(t *testing.T) {
	var mu sync.Mutex
	var shown []string
	h := newOrgHost(t, func(it Item) error { mu.Lock(); shown = append(shown, it.Text); mu.Unlock(); return nil })
	at := time.Now().Add(-time.Second).UTC().Format(time.RFC3339Nano)
	h.mu.Lock()
	h.st.Schedules["o"] = Schedule{ID: "o", At: at, Timezone: "UTC", Action: ScheduleAction{Kind: "notify", Text: "开会",
		Channel: json.RawMessage(`{"source":"org","thread":"g","address":{"turnId":"turn-3"}}`)}}
	h.st.Schedules["c"] = Schedule{ID: "c", At: at, Timezone: "UTC", Action: ScheduleAction{Kind: "notify", Text: "喝水"}}
	h.mu.Unlock()
	h.poke()
	// Without the link the org reminder waits; the personal one is shown.
	if err := waitUntil(func() bool { mu.Lock(); defer mu.Unlock(); return len(shown) == 1 }); err != nil {
		t.Fatal("personal reminder held up")
	}
	f, err := dialOrg(t, h, "")
	if err != nil {
		t.Fatal(err)
	}
	h.poke()
	if err := waitUntil(func() bool { f.mu.Lock(); defer f.mu.Unlock(); return len(f.sent) == 1 }); err != nil {
		t.Fatal("org reminder not sent over the link")
	}
	mu.Lock()
	defer mu.Unlock()
	f.mu.Lock()
	defer f.mu.Unlock()
	msg, _ := f.sent[0]["message"].(map[string]any)
	if len(shown) != 1 || shown[0] != "⏰ 喝水" || msg["text"] != "⏰ 开会" || f.sent[0]["turn_id"] != "turn-3" {
		t.Fatalf("view %v, org %v", shown, f.sent)
	}
}

// Two reported occurrences of one recurrence both reach the engine.
func TestOrgFiredEachOccurrenceReachesEngine(t *testing.T) {
	h := newOrgHost(t, func(Item) error { return nil })
	f, err := dialOrg(t, h, "")
	if err != nil {
		t.Fatal(err)
	}
	first := time.Now().Add(time.Hour).UTC()
	second := first.Add(24 * time.Hour)
	h.mu.Lock()
	h.st.Schedules["r"] = Schedule{ID: "r", At: first.Format(time.RFC3339Nano), Recurrence: "FREQ=DAILY", Timezone: "UTC", Action: ScheduleAction{Kind: "notify", Text: "x"}}
	h.mu.Unlock()
	for _, at := range []time.Time{first, second} {
		if err := f.call(t, "org.fired", map[string]string{"id": "r", "at": at.Format(time.RFC3339Nano)}, nil); err != nil {
			t.Fatal(err)
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.st.Fired) != 2 || !h.st.Fired[1].Recurring {
		t.Fatalf("fired %+v", h.st.Fired)
	}
}

func waitUntil(cond func() bool) error {
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if cond() {
			return nil
		}
	}
	return errors.New("timed out")
}

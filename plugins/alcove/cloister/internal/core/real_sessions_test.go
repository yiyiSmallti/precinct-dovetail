package core

// TestRealSessions runs the session upload (Charter ADR 0013 S1,
// internal/sessup) against a real Cloister sync with the session repository
// (API 1.10.0), through a proxy that breaks the way networks and old
// servers do. Alcove is a fake ledger: it hands out events already masked
// (its own e2e checks the masking); this test checks what the plugin does
// with them:
//
//   - an old Cloister (version 1.9.0, /v1/sessions 404): nothing goes up,
//     the notice says the conversations wait, and once it is upgraded the
//     backlog goes up from seq 1;
//   - three turns, one segment each, seqs continuous in Cloister, the
//     events as Alcove gave them, read with the organization's key;
//   - offline for two turns, then caught up;
//   - an answer lost after Cloister stored the segment: the resend is the
//     same segment_id and Cloister says duplicate;
//   - a restart with a segment pending: resent byte for byte, then new turns;
//   - a workspace marked later: the conversation it already had is found
//     and goes up without any new change notice;
//   - the pending segment deleted from disk while Cloister has it: the
//     next, larger segment fails once on the network and the plugin
//     restarts before any 409; then it gets the 409 and takes Cloister's
//     segments as its own by seq;
//   - the end of the conversation, and a personal workspace's conversation
//     never sent;
//   - a deletion interrupted after it was saved: at the next start the
//     folder, the pending segment (a cut-off rewrite of it too) and the
//     upload state all go;
//   - the organization workspaces wiped (membership kept): a turn not yet
//     sent goes up in the last push, then the upload state is gone.
//
// Besides TestRealOrgWorkspace's variables it needs the sync to be at API
// 1.10.0; an older one skips (e2e/d4-org-plugin.sh reports that).

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	alcove "github.com/yiyiSmallti/precinct-dovetail/sdk/alcove-plugin-go"
)

// ---------- Alcove's session ledger ----------

type ledgerSess struct {
	ws, task, status string
	events           []json.RawMessage
}

type fakeLedger struct {
	mu       sync.Mutex
	sessions map[string]*ledgerSess
	conf     map[string][3]any // workspace → {upload, notice, pending}
	keys     map[string]bool   // keys asked to mask with
}

func newFakeLedger() *fakeLedger {
	return &fakeLedger{sessions: map[string]*ledgerSess{}, conf: map[string][3]any{}, keys: map[string]bool{}}
}

// turn appends a user message and an answer (with a placeholder the device
// masking left) and returns the last seq.
func (l *fakeLedger) turn(ws, sid, task, text string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	s := l.sessions[sid]
	if s == nil {
		s = &ledgerSess{ws: ws, task: task, status: "running"}
		l.sessions[sid] = s
	}
	at := time.Now().UTC().Format(time.RFC3339Nano)
	for _, e := range []map[string]any{
		{"type": "message", "role": "user", "text": text},
		{"type": "message", "role": "assistant", "text": "好的，已记下 {{PHONE_abcdefgh}}：" + text},
	} {
		e["seq"], e["at"] = len(s.events)+1, at
		b, _ := json.Marshal(e)
		s.events = append(s.events, b)
	}
	return len(s.events)
}

func (l *fakeLedger) end(sid string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.sessions[sid].status = "done"
	return len(l.sessions[sid].events)
}

func (l *fakeLedger) config(ws string) (upload, notice string, pending int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	c := l.conf[ws]
	upload, _ = c[0].(string)
	notice, _ = c[1].(string)
	pending, _ = c[2].(int)
	return
}

func (h *fakeHost) SessionsConfigure(_ context.Context, ws, upload, notice string, pending int) error {
	if h.ledger == nil {
		return fmt.Errorf("no session_export")
	}
	h.ledger.mu.Lock()
	h.ledger.conf[ws] = [3]any{upload, notice, pending}
	h.ledger.mu.Unlock()
	return nil
}

func (h *fakeHost) SessionsList(_ context.Context, ws, _ string) ([]alcove.SessionInfo, error) {
	if h.ledger == nil {
		return nil, fmt.Errorf("no session_export")
	}
	h.ledger.mu.Lock()
	defer h.ledger.mu.Unlock()
	var out []alcove.SessionInfo
	for id, s := range h.ledger.sessions {
		if s.ws == ws {
			out = append(out, alcove.SessionInfo{SessionID: id, TaskID: s.task, Seq: len(s.events), Status: s.status})
		}
	}
	return out, nil
}

func (h *fakeHost) SessionsRead(_ context.Context, ws, sid string, from, limit int, r alcove.SessionRedaction) (alcove.SessionPage, error) {
	var p alcove.SessionPage
	if h.ledger == nil {
		return p, fmt.Errorf("no session_export")
	}
	l := h.ledger
	l.mu.Lock()
	defer l.mu.Unlock()
	l.keys[r.Key] = true
	s := l.sessions[sid]
	if s == nil || s.ws != ws {
		return p, fmt.Errorf("no session %s in %s", sid, ws)
	}
	p.Manifest = map[string]any{"id": sid, "workspace": ws, "tasks": []any{s.task}, "agentSessions": []any{}, "kind": "task",
		"runtime": "index", "executor": "index", "mode": "local", "status": s.status, "startedAt": "2026-12-07T10:00:00Z", "title": "季度报告"}
	if s.status == "done" {
		p.Manifest["endedAt"] = time.Now().UTC().Format(time.RFC3339Nano)
	}
	for i := max(from, 1); i <= len(s.events) && len(p.Events) < limit; i++ {
		p.Events = append(p.Events, s.events[i-1])
	}
	p.LastSeq = len(s.events)
	p.More = from+len(p.Events) <= len(s.events)
	p.Redaction.Version = "alcove-sessions/1+gatehouse-rules/1"
	p.Redaction.Hits = map[string]int{"PHONE": len(p.Events) / 2}
	return p, nil
}

// ---------- a proxy that breaks ----------

type appendRec struct {
	segment, bodySHA string
	status           int // what the plugin saw
	duplicate        bool
	forwarded        bool
}

type sessProxy struct {
	mu      sync.Mutex
	mode    string // "", "old", "down", "drop-once", "drop"
	appends []appendRec
	*httptest.Server
}

func (p *sessProxy) set(m string) { p.mu.Lock(); p.mode = m; p.mu.Unlock() }

func (p *sessProxy) log() []appendRec {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]appendRec(nil), p.appends...)
}

func newSessProxy(t *testing.T, target string) *sessProxy {
	u, err := url.Parse(target)
	if err != nil {
		t.Fatal(err)
	}
	rp := httputil.NewSingleHostReverseProxy(u)
	p := &sessProxy{}
	p.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sess := strings.HasPrefix(r.URL.Path, "/v1/sessions")
		p.mu.Lock()
		mode := p.mode
		if mode == "drop-once" && sess && r.Method == "POST" {
			p.mode = ""
		}
		p.mu.Unlock()
		switch {
		case mode == "old" && r.URL.Path == "/v1/health":
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"status":"ok","version":"1.9.0"}`)
			return
		case mode == "old" && sess:
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(404)
			io.WriteString(w, `{"error":"not_found","message":"no such route"}`)
			return
		case mode == "down" && sess:
			http.Error(w, "bad gateway", 502)
			return
		}
		if !sess || r.Method != "POST" {
			rp.ServeHTTP(w, r)
			return
		}
		// An append: forward it, note what came back, and lose the answer
		// when asked to.
		body, _ := io.ReadAll(r.Body)
		sum := sha256.Sum256(body)
		req, _ := http.NewRequestWithContext(r.Context(), "POST", strings.TrimRight(target, "/")+r.URL.RequestURI(), strings.NewReader(string(body)))
		req.Header = r.Header.Clone()
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			http.Error(w, err.Error(), 502)
			return
		}
		rb, _ := io.ReadAll(res.Body)
		res.Body.Close()
		var out struct {
			Duplicate bool `json:"duplicate"`
		}
		json.Unmarshal(rb, &out)
		rec := appendRec{segment: r.URL.Query().Get("segment_id"), bodySHA: hex.EncodeToString(sum[:]), status: res.StatusCode, duplicate: out.Duplicate, forwarded: true}
		if mode == "drop" || mode == "drop-once" {
			rec.status = 502
			p.mu.Lock()
			p.appends = append(p.appends, rec)
			p.mu.Unlock()
			http.Error(w, "connection reset", 502)
			return
		}
		p.mu.Lock()
		p.appends = append(p.appends, rec)
		p.mu.Unlock()
		for k, v := range res.Header {
			w.Header()[k] = v
		}
		w.WriteHeader(res.StatusCode)
		w.Write(rb)
	}))
	t.Cleanup(p.Close)
	return p
}

// ---------- reading Cloister back ----------

func cloudGet(t *testing.T, c *Core, sync, path string, out any) int {
	t.Helper()
	status := 0
	err := c.call(context.Background(), func(tok string) error {
		req, _ := http.NewRequest("GET", sync+path, nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			return err
		}
		defer res.Body.Close()
		status = res.StatusCode
		if status == 200 && out != nil {
			return json.NewDecoder(res.Body).Decode(out)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("GET %s: %v", path, err)
	}
	return status
}

func cloudLength(t *testing.T, c *Core, sync, id string) int {
	var s struct {
		Length int `json:"length"`
	}
	if cloudGet(t, c, sync, "/v1/sessions/"+id, &s) != 200 {
		return -1
	}
	return s.Length
}

func newUUID() string {
	b := make([]byte, 16)
	rand.Read(b)
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}

func TestRealSessions(t *testing.T) {
	_, _, syncURL, _ := realEnv(t)
	ctx := context.Background()
	var health struct {
		Version string `json:"version"`
	}
	if res, err := http.Get(syncURL + "/v1/health"); err == nil {
		json.NewDecoder(res.Body).Decode(&health)
		res.Body.Close()
	}
	if !versionAtLeast(health.Version, "1.10.0") {
		t.Skipf("sync is API %q, without the session repository", health.Version)
	}
	px := newSessProxy(t, syncURL)
	px.set("old")

	root := t.TempDir()
	dirA, personal, dirB := filepath.Join(root, "季度报告"), filepath.Join(root, "个人笔记"), filepath.Join(root, "后来标记")
	os.MkdirAll(dirA, 0o755)
	os.MkdirAll(dirB, 0o755)
	os.MkdirAll(personal, 0o755)
	os.WriteFile(filepath.Join(dirA, "notes.md"), []byte("# 季度报告\n"), 0o644)
	h := newFakeHost()
	h.ledger = newFakeLedger()
	h.ws = []alcove.Workspace{{ID: "wA", Name: "季度报告", Dir: dirA, Profile: "default"}, {ID: "wP", Name: "个人笔记", Dir: personal, Profile: "default"}, {ID: "wB", Name: "后来标记", Dir: dirB, Profile: "default"}}
	A, cfg := realJoinWith(t, "会话测试机", h, func(c *Config) {
		c.SyncURL = px.URL
		c.SessionExport = true
		c.SessionPace, c.SessionRetry, c.SessionProbe = 50*time.Millisecond, 200*time.Millisecond, 1500*time.Millisecond
	})
	if A.Sessions() == nil {
		t.Fatal("no uploader with session_export")
	}
	A.loadWorkspaces(ctx)
	b, _ := json.Marshal(map[string]any{"values": map[string]any{"mark:wA": "new:internal", "mark:wP": ""}})
	if err := A.UIAction(ctx, SettingsID, "mark_apply:wA", b); err != nil {
		t.Fatal(err)
	}
	if ws(A, "wA").CloudID == "" {
		t.Fatal("wA was not marked")
	}
	sid, personalSID := newUUID(), newUUID()
	cur := func(c *Core) int { s, _ := c.Sessions().State(sid); return s.Cursor }
	turn := func(c *Core, text string) int {
		seq := h.ledger.turn("wA", sid, "chat-1", text)
		c.SessionChanged(alcove.SessionChanged{WorkspaceID: "wA", SessionID: sid, Seq: seq, Reason: "turn"})
		return seq
	}
	okAppends := func() (n int) {
		for _, r := range px.log() {
			if r.status == 200 && !r.duplicate {
				n++
			}
		}
		return
	}

	// ---------- an old Cloister: the conversation waits ----------
	seq := turn(A, "第一轮：整理三季度数字")
	pseq := h.ledger.turn("wP", personalSID, "chat-9", "个人的事")
	A.SessionChanged(alcove.SessionChanged{WorkspaceID: "wP", SessionID: personalSID, Seq: pseq, Reason: "turn"})
	waitFor(t, "the waiting notice", 10*time.Second, func() bool {
		_, notice, pending := h.ledger.config("wA")
		return strings.Contains(notice, "暂存本机") && pending == seq
	})
	if len(px.log()) != 0 {
		t.Fatalf("appends to an old Cloister: %+v", px.log())
	}
	t.Logf("old Cloister: %d events wait, notice %q", seq, func() string { _, n, _ := h.ledger.config("wA"); return n }())

	// ---------- upgraded: the backlog goes up ----------
	px.set("")
	waitFor(t, "the backlog after the upgrade", 15*time.Second, func() bool { return cur(A) == seq })
	if n := cloudLength(t, A, syncURL, sid); n != seq {
		t.Fatalf("Cloister holds %d events, want %d", n, seq)
	}
	if _, notice, pending := h.ledger.config("wA"); !strings.Contains(notice, "会上传到连廊") || pending != 0 {
		t.Fatalf("notice after the upgrade: %q pending %d", notice, pending)
	}

	// ---------- three turns, three segments ----------
	before := okAppends()
	for i := 2; i <= 4; i++ {
		seq = turn(A, fmt.Sprintf("第 %d 轮", i))
		waitFor(t, fmt.Sprintf("turn %d confirmed", i), 10*time.Second, func() bool { return cur(A) == seq })
	}
	if n := okAppends() - before; n != 3 {
		t.Fatalf("three turns went up in %d segments", n)
	}
	var cfgKey struct {
		RedactionKey string `json:"redaction_key"`
	}
	cloudGet(t, A, syncURL, "/v1/sessions/config", &cfgKey)
	h.ledger.mu.Lock()
	keys := len(h.ledger.keys)
	keyOK := h.ledger.keys[cfgKey.RedactionKey]
	h.ledger.mu.Unlock()
	if cfgKey.RedactionKey == "" || !keyOK || keys != 1 {
		t.Fatalf("Alcove was asked to mask with %d keys, the organization's among them: %v", keys, keyOK)
	}
	checkEvents := func(want int) {
		t.Helper()
		var page struct {
			Events []map[string]any `json:"events"`
			Length int              `json:"length"`
		}
		if st := cloudGet(t, A, syncURL, fmt.Sprintf("/v1/sessions/%s/events?offset=0&limit=1000", sid), &page); st != 200 {
			t.Fatalf("reading the events: %d", st)
		}
		if page.Length != want || len(page.Events) != want {
			t.Fatalf("Cloister: length %d, %d events, want %d", page.Length, len(page.Events), want)
		}
		h.ledger.mu.Lock()
		local := h.ledger.sessions[sid].events
		h.ledger.mu.Unlock()
		for i, e := range page.Events {
			var l map[string]any
			json.Unmarshal(local[i], &l)
			if fmt.Sprint(e["seq"]) != fmt.Sprint(i+1) || e["text"] != l["text"] || e["type"] != l["type"] {
				t.Fatalf("event %d: Cloister %v, Alcove %v", i+1, e, l)
			}
		}
	}
	checkEvents(seq)
	t.Logf("three turns: seq 1..%d continuous, placeholders as Alcove gave them", seq)

	// ---------- a workspace marked later ----------
	bSID := newUUID()
	bseq := h.ledger.turn("wB", bSID, "chat-2", "标记之前就有的对话")
	b, _ = json.Marshal(map[string]any{"values": map[string]any{"mark:wB": "new:internal"}})
	if err := A.UIAction(ctx, SettingsID, "mark_apply:wB", b); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the conversation wB had before it was marked", 15*time.Second, func() bool {
		s, _ := A.Sessions().State(bSID)
		return s.Cursor == bseq
	})
	if n := cloudLength(t, A, syncURL, bSID); n != bseq {
		t.Fatalf("wB's conversation: Cloister holds %d, want %d", n, bseq)
	}
	t.Logf("marked later: wB's earlier conversation found and sent (%d events) with no change notice", bseq)

	// ---------- offline for two turns ----------
	px.set("down")
	turn(A, "离线第一轮")
	seq = turn(A, "离线第二轮")
	waitFor(t, "the pending count", 10*time.Second, func() bool { _, _, p := h.ledger.config("wA"); return p == 4 })
	if n := cloudLength(t, A, syncURL, sid); n != seq-4 {
		t.Fatalf("offline, Cloister holds %d", n)
	}
	px.set("")
	waitFor(t, "catch-up", 15*time.Second, func() bool { return cur(A) == seq })
	checkEvents(seq)
	t.Logf("offline two turns, caught up to %d", seq)

	// ---------- an answer lost after Cloister stored it ----------
	px.set("drop-once")
	seq = turn(A, "回包丢了的一轮")
	waitFor(t, "the resend", 15*time.Second, func() bool { return cur(A) == seq })
	lg := px.log()
	if len(lg) < 2 || lg[len(lg)-2].status != 502 || !lg[len(lg)-1].duplicate || lg[len(lg)-2].segment != lg[len(lg)-1].segment {
		t.Fatalf("lost answer: %+v", lg[max(len(lg)-3, 0):])
	}
	checkEvents(seq)
	t.Logf("lost answer: %s resent, Cloister said duplicate", lg[len(lg)-1].segment)

	// ---------- a restart with a segment pending ----------
	pendingFile := filepath.Join(cfg.DataDir, "sessions", "pending", sid+".json")
	px.set("down")
	seq = turn(A, "重启前没送到的一轮")
	waitFor(t, "a pending segment", 10*time.Second, func() bool { _, err := os.Stat(pendingFile); return err == nil })
	var pend struct {
		SegmentID string `json:"segmentId"`
		Body      string `json:"body"`
	}
	pb, _ := os.ReadFile(pendingFile)
	json.Unmarshal(pb, &pend)
	A.Close()
	h.ledger.turn("wA", sid, "chat-1", "插件停着时的一轮") // found by the listing at start
	seq += 2
	px.set("")
	A2, err := New(cfg, h)
	if err != nil {
		t.Fatal(err)
	}
	A2.Start()
	t.Cleanup(A2.Close)
	waitFor(t, "the pending segment after the restart", 20*time.Second, func() bool { return cur(A2) == seq })
	sum := sha256.Sum256([]byte(pend.Body))
	found := false
	for _, r := range px.log() {
		if r.segment == pend.SegmentID && r.status == 200 {
			found = r.bodySHA == hex.EncodeToString(sum[:])
		}
	}
	if !found {
		t.Fatalf("the pending segment %s was not resent byte for byte", pend.SegmentID)
	}
	seq = turn(A2, "重启后的一轮")
	waitFor(t, "a turn after the restart", 10*time.Second, func() bool { return cur(A2) == seq })
	checkEvents(seq)
	t.Logf("restart: %s resent byte for byte, then up to %d", pend.SegmentID, seq)

	// ---------- the pending segment lost from disk ----------
	px.set("drop")
	seq = turn(A2, "存下了但回包和待确认段都丢了")
	waitFor(t, "Cloister storing the dropped segment", 10*time.Second, func() bool { return cloudLength(t, A2, syncURL, sid) == seq })
	A2.Close()
	if err := os.Remove(pendingFile); err != nil {
		t.Fatalf("no pending segment to lose: %v", err)
	}
	h.ledger.turn("wA", sid, "chat-1", "之后又一轮")
	seq += 2
	// The replacement segment's first try fails on the network, and the
	// plugin restarts before it ever sees the 409.
	px.set("down")
	A3x, err := New(cfg, h)
	if err != nil {
		t.Fatal(err)
	}
	A3x.Start()
	waitFor(t, "the replacement segment on disk", 10*time.Second, func() bool { _, err := os.Stat(pendingFile); return err == nil })
	A3x.Close()
	px.set("")
	conflicts := 0
	A3, err := New(cfg, h)
	if err != nil {
		t.Fatal(err)
	}
	A3.Start()
	t.Cleanup(A3.Close)
	waitFor(t, "adopting Cloister's segment", 20*time.Second, func() bool { return cur(A3) == seq })
	for _, r := range px.log() {
		if r.status == 409 {
			conflicts++
		}
	}
	if conflicts != 1 || len(A3.Sessions().Stalled()) != 0 {
		t.Fatalf("adopt: %d conflicts, stalled %v", conflicts, A3.Sessions().Stalled())
	}
	checkEvents(seq)
	t.Logf("lost pending segment, retried after a restart: one 409, Cloister's segment taken by seq, up to %d", seq)

	// ---------- the end; the personal conversation ----------
	seq = h.ledger.end(sid)
	A3.SessionChanged(alcove.SessionChanged{WorkspaceID: "wA", SessionID: sid, Seq: seq, Reason: "end"})
	var s struct {
		Status  string `json:"status"`
		EndedAt string `json:"ended_at"`
		Member  string `json:"member"`
	}
	waitFor(t, "the end", 10*time.Second, func() bool {
		cloudGet(t, A3, syncURL, "/v1/sessions/"+sid, &s)
		return s.Status == "done" && s.EndedAt != ""
	})
	if st := cloudGet(t, A3, syncURL, "/v1/sessions/"+personalSID, nil); st != 404 {
		t.Fatalf("the personal conversation: %d", st)
	}
	for _, r := range px.log() {
		if strings.HasPrefix(r.segment, personalSID) {
			t.Fatal("a personal segment was sent")
		}
	}
	t.Logf("ended at %s; the personal conversation never sent; %d appends in all", s.EndedAt, len(px.log()))

	// ---------- a deletion interrupted, finished at the next start ----------
	// wB has a turn that could not go up (a pending segment), then the
	// plugin stops right after the wipe saved the deletion: at the next
	// start the folder goes and so does wB's upload state.
	px.set("down")
	bseq = h.ledger.turn("wB", bSID, "chat-2", "删除被打断前的一轮")
	A3.SessionChanged(alcove.SessionChanged{WorkspaceID: "wB", SessionID: bSID, Seq: bseq, Reason: "turn"})
	bPending := filepath.Join(cfg.DataDir, "sessions", "pending", bSID+".json")
	waitFor(t, "wB's pending segment", 10*time.Second, func() bool { _, err := os.Stat(bPending); return err == nil })
	A3.Close()
	// A rewrite of that segment was cut off before its rename: the
	// conversation also sits in the temporary file, which goes too.
	bTmp := bPending + ".tmp"
	if err := os.WriteFile(bTmp, []byte(`{"segment":"cut off`), 0o600); err != nil {
		t.Fatal(err)
	}
	stPath := filepath.Join(cfg.DataDir, StateFile)
	var st map[string]any
	sb, _ := os.ReadFile(stPath)
	if err := json.Unmarshal(sb, &st); err != nil {
		t.Fatal(err)
	}
	wss, _ := st["workspaces"].(map[string]any)
	delete(wss, "wB")
	st["deleting"] = map[string]any{"wB": dirB}
	sb, _ = json.Marshal(st)
	os.WriteFile(stPath, sb, 0o600)
	px.set("")
	A4, err := New(cfg, h)
	if err != nil {
		t.Fatal(err)
	}
	A4.Start()
	t.Cleanup(A4.Close)
	waitFor(t, "the interrupted deletion finished", 15*time.Second, func() bool {
		_, err := os.Stat(dirB)
		_, perr := os.Stat(bPending)
		_, terr := os.Stat(bTmp)
		_, ok := A4.Sessions().State(bSID)
		return os.IsNotExist(err) && os.IsNotExist(perr) && os.IsNotExist(terr) && !ok
	})
	t.Logf("interrupted deletion: at the next start wB's folder, pending segment (its cut-off rewrite too) and upload state are gone")

	// ---------- the organization workspaces wiped, membership kept ----------
	sid2 := newUUID()
	seq2 := h.ledger.turn("wA", sid2, "chat-3", "删除前最后一轮")
	A4.SessionChanged(alcove.SessionChanged{WorkspaceID: "wA", SessionID: sid2, Seq: seq2, Reason: "turn"})
	A4.wipeWorkspaces("测试：组织工作区从本机删除")
	waitFor(t, "the last push before the folders go", 15*time.Second, func() bool {
		_, err := os.Stat(dirA)
		return os.IsNotExist(err)
	})
	if n := cloudLength(t, A4, syncURL, sid2); n != seq2 {
		t.Fatalf("after the wipe Cloister holds %d of %d events", n, seq2)
	}
	if _, ok := A4.Sessions().State(sid2); ok {
		t.Fatal("the upload state stayed after the folder was deleted")
	}
	t.Logf("wipe: the last turn went up (%d events), the upload state gone", seq2)
}

func versionAtLeast(have, want string) bool {
	var h, w [3]int
	fmt.Sscanf(strings.TrimPrefix(have, "v"), "%d.%d.%d", &h[0], &h[1], &h[2])
	fmt.Sscanf(want, "%d.%d.%d", &w[0], &w[1], &w[2])
	for i := range h {
		if h[i] != w[i] {
			return h[i] > w[i]
		}
	}
	return true
}

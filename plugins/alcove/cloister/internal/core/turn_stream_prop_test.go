package core

import (
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"pgregory.net/rapid"
)

// withChecks runs rapid with at most n cases (unless -rapid.checks asks for
// fewer): each case here starts a Core against an HTTP stream.
func withChecks(t *testing.T, n int, prop func(*rapid.T)) {
	f := flag.Lookup("rapid.checks")
	old := f.Value.String()
	if v, _ := strconv.Atoi(old); v > n {
		f.Value.Set(strconv.Itoa(n))
		defer f.Value.Set(old)
	}
	rapid.Check(t, prop)
}

func propWait(t *rapid.T, what string, cond func() bool) {
	for end := time.Now().Add(8 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if cond() {
			return
		}
	}
	t.Fatalf("timed out waiting for %s", what)
}

// [N23 4a7481b] A turn and the cursor that acknowledges it are one write: in
// any stream of turns and other events, when the state file cannot be
// written while the batch arrives, the client reconnects from the last
// stored cursor, so every turn is delivered to daily and stored, and the
// cursor ends at the last event.
func TestProp_TurnsSurviveStateWriteFailures(t *testing.T) {
	withChecks(t, 15, func(rt *rapid.T) {
		kinds := rapid.SliceOfN(rapid.SampledFrom([]string{"turn", "turn", "policy"}), 1, 5).Draw(rt, "events")
		var batch []string
		var turns []string
		for i, k := range kinds {
			id := strconv.Itoa(i + 2)
			if k == "turn" {
				tid := "turn_" + id
				turns = append(turns, "trigger_"+id)
				batch = append(batch, fmt.Sprintf(`{"id":%q,"type":"bot.turn","turn":{"turn_id":%q,"triggers":[{"id":"trigger_%s","source":"client","threads":[{"source":"client","id":"main"}],"actor":{"source":"client","id":"u1"},"human":true,"text":"m%s","meta":{}}]}}`, id, tid, id, id))
			} else {
				batch = append(batch, fmt.Sprintf(`{"id":%q,"type":"policy.updated"}`, id))
			}
		}
		last := strconv.Itoa(len(kinds) + 1)

		dir, err := os.MkdirTemp("", "turnprop")
		if err != nil {
			rt.Fatal(err)
		}
		defer os.RemoveAll(dir)
		tmp := filepath.Join(dir, StateFile+".tmp")
		sendBatch := make(chan struct{})
		var streams atomic.Int32
		fc := &fakeCloister{t: t, approved: true, gen: 1, policyV: 1, instances: []map[string]any{
			{"instance_id": "bi_dev_1", "org_user_id": "u1", "kind": "device", "device_id": "dev_1", "state": "active"},
		}}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/v1/access/stream" {
				fc.serve(w, r)
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			flush := w.(http.Flusher)
			n := streams.Add(1)
			if n == 1 {
				fmt.Fprint(w, "data: {\"id\":\"1\",\"type\":\"fixture.checkpoint\"}\n\n")
				flush.Flush()
				select {
				case <-sendBatch:
				case <-r.Context().Done():
					return
				}
			} else {
				os.Remove(tmp) // the disk is back once the client reconnected
			}
			from, _ := strconv.Atoi(r.Header.Get("Last-Event-ID"))
			for i, ev := range batch {
				if i+2 > from {
					fmt.Fprintf(w, "data: %s\n\n", ev)
				}
			}
			flush.Flush()
			<-r.Context().Done()
		}))
		defer srv.Close()

		h := newFakeHost()
		cfg := Config{DataDir: dir, LinkFile: filepath.Join(dir, "org-link.json"), Server: srv.URL, LinkPoll: 20 * time.Millisecond}
		daily := startFakeDaily(t, cfg.LinkFile, h)
		c, err := New(cfg, h)
		if err != nil {
			rt.Fatal(err)
		}
		c.st.OrgID, c.st.OrgUserID, c.st.DeviceID, c.st.DeviceState = "org_t", "u1", "dev_1", "approved"
		c.st.RefreshToken = "fixture-refresh"
		c.token, c.tokenExp = "org-1", time.Now().Add(15*time.Minute)
		c.Start()
		defer c.Close()
		cursor := func() string {
			c.mu.Lock()
			defer c.mu.Unlock()
			return c.st.LastEventID
		}
		propWait(rt, "the checkpoint", func() bool { return cursor() == "1" })
		if err := os.Mkdir(tmp, 0o700); err != nil {
			rt.Fatal(err)
		}
		close(sendBatch)
		// The disk comes back by itself a moment later too, so a client that
		// went on reading would store the events after the lost turn.
		time.AfterFunc(300*time.Millisecond, func() { os.Remove(tmp) })
		propWait(rt, "the cursor at the last event", func() bool { return cursor() == last })
		propWait(rt, "every turn delivered", func() bool {
			daily.mu.Lock()
			defer daily.mu.Unlock()
			return len(daily.triggers) >= len(turns)
		})
		daily.mu.Lock()
		got := map[string]bool{}
		for _, tr := range daily.triggers {
			got[fmt.Sprint(tr["id"])] = true
		}
		daily.mu.Unlock()
		for _, id := range turns {
			if !got[id] {
				rt.Fatalf("turn with %s never delivered; delivered %v", id, got)
			}
		}
		b, err := os.ReadFile(filepath.Join(dir, StateFile))
		if err != nil {
			rt.Fatal(err)
		}
		var saved State
		if err := json.Unmarshal(b, &saved); err != nil {
			rt.Fatal(err)
		}
		for i, k := range kinds {
			if k == "turn" && saved.Turns["turn_"+strconv.Itoa(i+2)] == nil {
				rt.Fatalf("turn_%d not stored; cursor %q", i+2, saved.LastEventID)
			}
		}
	})
}

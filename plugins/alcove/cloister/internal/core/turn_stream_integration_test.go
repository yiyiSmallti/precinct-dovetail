package core

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

// A turn and the cursor that acknowledges it share one on-disk write. If that
// write fails, reading a later event would let it acknowledge the lost turn.
func TestTurnStorageFailureReconnectsBeforeFollowingEvent(t *testing.T) {
	const checkpoint = "1"
	const turnID = "turn_replayed"
	const turnEvent = `{"id":"2","type":"bot.turn","turn":{"turn_id":"turn_replayed","triggers":[{"id":"trigger_replayed","source":"client","threads":[{"source":"client","id":"main"}],"actor":{"source":"client","id":"u1"},"human":true,"text":"replay me","meta":{}}]}}`
	const afterTurn = `{"id":"3","type":"policy.updated"}`
	const last = "3"

	dir := t.TempDir()
	tmp := filepath.Join(dir, StateFile+".tmp")
	sendBatch := make(chan struct{})
	disconnected := make(chan struct{})
	resumedFrom := make(chan string, 1)
	var streams atomic.Int32
	var diskFault atomic.Bool

	fc := &fakeCloister{t: t, approved: true, gen: 1, policyV: 1, instances: []map[string]any{
		{"instance_id": "bi_dev_1", "org_user_id": "u1", "kind": "device", "device_id": "dev_1", "state": "active"},
	}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/access/stream" {
			// On a healthy client this fetch is made while reconnecting. A
			// client that ignores the failure makes it for the following
			// event on the first stream, and can then save the wrong cursor.
			if r.URL.Path == "/v1/access/policy" && diskFault.CompareAndSwap(true, false) {
				if err := os.Remove(tmp); err != nil {
					t.Errorf("restore state writes: %v", err)
				}
				fc.with(func() { fc.policyV = 2 })
			}
			fc.serve(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		flush := w.(http.Flusher)
		if n := streams.Add(1); n == 1 {
			fmt.Fprintf(w, "data: {\"id\":%q,\"type\":\"fixture.checkpoint\"}\n\n", checkpoint)
			flush.Flush()
			select {
			case <-sendBatch:
				fmt.Fprintf(w, "data: %s\n\ndata: %s\n\n", turnEvent, afterTurn)
				flush.Flush()
			case <-r.Context().Done():
			}
			<-r.Context().Done()
			close(disconnected)
			return
		}
		cursor := r.Header.Get("Last-Event-ID")
		select {
		case resumedFrom <- cursor:
		default:
		}
		if cursor == checkpoint {
			fmt.Fprintf(w, "data: %s\n\n", turnEvent)
		}
		if cursor != last {
			fmt.Fprintf(w, "data: %s\n\n", afterTurn)
		}
		flush.Flush()
		<-r.Context().Done()
	}))
	t.Cleanup(srv.Close)

	h := newFakeHost()
	cfg := Config{DataDir: dir, LinkFile: filepath.Join(dir, "org-link.json"), Server: srv.URL, LinkPoll: 20 * time.Millisecond}
	daily := startFakeDaily(t, cfg.LinkFile, h)
	c, err := New(cfg, h)
	if err != nil {
		t.Fatal(err)
	}
	c.st.OrgID, c.st.OrgUserID, c.st.DeviceID, c.st.DeviceState = "org_t", "u1", "dev_1", "approved"
	c.st.RefreshToken = "fixture-refresh"
	c.token, c.tokenExp = "org-1", time.Now().Add(15*time.Minute)
	c.Start()
	t.Cleanup(c.Close)

	cursor := func() string {
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.st.LastEventID
	}
	eventually(t, "persisted checkpoint before the failing turn", func() bool { return cursor() == checkpoint })
	// A directory at the temporary file path makes writes fail even when
	// the test is running as root.
	if err := os.Mkdir(tmp, 0o700); err != nil {
		t.Fatal(err)
	}
	diskFault.Store(true)
	close(sendBatch)

	eventually(t, "stream reconnect or a skipped turn", func() bool { return len(resumedFrom) > 0 || cursor() == last })
	select {
	case got := <-resumedFrom:
		if got != checkpoint {
			t.Fatalf("reconnect Last-Event-ID = %q, want %q before the failed turn", got, checkpoint)
		}
	default:
		t.Fatalf("original stream advanced to %q past the failed turn instead of reconnecting", cursor())
	}
	eventually(t, "failed stream disconnected by the client", func() bool {
		select {
		case <-disconnected:
			return true
		default:
			return false
		}
	})
	eventually(t, "replayed trigger delivered and following event processed", func() bool {
		if cursor() != last {
			return false
		}
		daily.mu.Lock()
		defer daily.mu.Unlock()
		return len(daily.triggers) == 1 && daily.triggers[0]["id"] == "trigger_replayed"
	})

	var saved State
	if err := json.Unmarshal([]byte(stateFile(t, c)), &saved); err != nil {
		t.Fatal(err)
	}
	if saved.LastEventID != last || saved.Turns[turnID] == nil || saved.PolicyVersion != 2 {
		t.Fatalf("disk state after replay: cursor=%q, turn persisted=%t, policy=%d",
			saved.LastEventID, saved.Turns[turnID] != nil, saved.PolicyVersion)
	}
}

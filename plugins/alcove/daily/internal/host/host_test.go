package host

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func newTestHost(t *testing.T, post func(Item) error) *Host {
	t.Helper()
	dir := t.TempDir()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	h, err := New(Config{BotDir: dir, Listener: ln, Endpoint: ln.Addr().String(),
		Launch: func(context.Context, map[string]string) error { return errors.New("no engine in this test") },
		Post:   func(_ context.Context, it Item) error { return post(it) }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h.Close)
	return h
}

// An input that could not be stored is not acknowledged, and Alcove's resend
// of the same id is taken once the disk works again.
func TestInputNotAcknowledgedUnlessStored(t *testing.T) {
	h := newTestHost(t, func(Item) error { return nil })
	// A directory where the temp state file goes makes every save fail.
	blocker := filepath.Join(h.cfg.BotDir, StateFile+".tmp")
	os.Mkdir(blocker, 0o700)
	if err := h.Input("in-1", "hi", time.Now()); err == nil {
		t.Fatal("input acknowledged without being stored")
	}
	os.Remove(blocker)
	if err := h.Input("in-1", "hi", time.Now()); err != nil {
		t.Fatal(err)
	}
	st, err := loadState(h.cfg.BotDir)
	if err != nil || len(st.Backlog) != 1 {
		t.Fatalf("stored backlog %v, %v", st, err)
	}
}

// A reminder whose inbox.post fails is kept and shown on a later try.
func TestReminderRetriedUntilShown(t *testing.T) {
	var mu sync.Mutex
	fails, shown := 1, []string{}
	h := newTestHost(t, func(it Item) error {
		mu.Lock()
		defer mu.Unlock()
		if fails > 0 {
			fails--
			return errors.New("view unavailable")
		}
		shown = append(shown, it.ID)
		return nil
	})
	at := time.Now().Add(-time.Second).UTC()
	h.mu.Lock()
	h.st.Schedules["s1"] = Schedule{ID: "s1", At: at.Format(time.RFC3339Nano), Timezone: "UTC", Action: ScheduleAction{Kind: "notify", Text: "喝水"}}
	h.mu.Unlock()
	h.Start()
	deadline := time.Now().Add(5 * time.Second)
	for {
		h.poke()
		mu.Lock()
		n := len(shown)
		mu.Unlock()
		if n == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("reminder never shown after a failed post")
		}
		time.Sleep(50 * time.Millisecond)
	}
	st, _ := loadState(h.cfg.BotDir)
	if len(st.Notices) != 0 || len(st.Fired) != 1 {
		t.Fatalf("state after showing: notices %v fired %v", st.Notices, st.Fired)
	}
}

// A card click is acknowledged only once stored; a failed save leaves the card answerable.
func TestActionNotAcknowledgedUnlessStored(t *testing.T) {
	h := newTestHost(t, func(Item) error { return nil })
	h.mu.Lock()
	h.st.Cards["m1"] = &card{TicketID: "t1", Text: "合并吗？",
		Actions: []MessageAction{{ID: "ok", Kind: "confirm", Label: "确认"}}, At: time.Now()}
	h.mu.Unlock()
	blocker := filepath.Join(h.cfg.BotDir, StateFile+".tmp")
	os.Mkdir(blocker, 0o700)
	if err := h.Action("m1", "ok"); err == nil {
		t.Fatal("action acknowledged without being stored")
	}
	h.mu.Lock()
	answered, backlog := h.st.Cards["m1"].Answered, len(h.st.Backlog)
	h.mu.Unlock()
	if answered != "" || backlog != 0 {
		t.Fatalf("failed action left answered=%q backlog=%d", answered, backlog)
	}
	os.Remove(blocker)
	if err := h.Action("m1", "ok"); err != nil {
		t.Fatal(err)
	}
	st, err := loadState(h.cfg.BotDir)
	if err != nil || st.Cards["m1"].Answered != "ok" || len(st.Backlog) != 1 {
		t.Fatalf("stored state %+v, %v", st, err)
	}
}

// An occurrence the engine has not acknowledged keeps its ledger entry past the retention period.
func TestLedgerKeptWhileFiredPending(t *testing.T) {
	dir := t.TempDir()
	at := time.Now().Add(-40 * 24 * time.Hour).UTC()
	s := &state{Ledger: map[string]time.Time{occurrence("s1", at): at, occurrence("s2", at): at},
		Fired: []Fired{{ID: "s1", At: at.Format(time.RFC3339Nano)}}, Inputs: map[string]time.Time{}, Cards: map[string]*card{}}
	if err := s.save(dir, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.Ledger[occurrence("s1", at)]; !ok {
		t.Fatal("pending occurrence dropped from the ledger")
	}
	if _, ok := s.Ledger[occurrence("s2", at)]; ok {
		t.Fatal("acknowledged old occurrence kept")
	}
}

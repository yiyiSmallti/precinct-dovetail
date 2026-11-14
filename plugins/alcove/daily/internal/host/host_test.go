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

// A message that asks to hear which button the person chose (settlement
// "report") is how the engine learns that a proposed change of settings was
// confirmed. How the host can get that wrong, written down before the code:
//   - the click is recorded here and the engine never hears of it;
//   - the engine is not running at that moment and the click is lost, or
//     nothing starts it;
//   - it is lost when the sidecar restarts between the click and the
//     engine's answer;
//   - a second click on the same card is reported as well;
//   - a card that did not ask is reported too, waking the engine for every
//     "later" a person taps.
func TestSettledActionWaitsForTheEngine(t *testing.T) {
	launched := make(chan struct{}, 4)
	dir := t.TempDir()
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	h, err := New(Config{BotDir: dir, Listener: ln, Endpoint: ln.Addr().String(),
		Launch: func(context.Context, map[string]string) error { launched <- struct{}{}; return nil },
		Post:   func(context.Context, Item) error { return nil }})
	if err != nil {
		t.Fatal(err)
	}
	h.mu.Lock()
	buttons := []MessageAction{{ID: "confirm", Kind: "confirm", Label: "确认修改"}, {ID: "reject", Kind: "reject", Label: "不改"}}
	h.st.Cards["confirm:p1"] = &card{Text: "要这样修改吗？", Actions: buttons, Settlement: "report", At: time.Now()}
	h.st.Cards["plain"] = &card{Text: "稍后提醒？", Actions: []MessageAction{{ID: "later", Kind: "later", Label: "稍后"}}, At: time.Now()}
	h.notBefore = time.Time{}
	h.mu.Unlock()
	h.Start()
	t.Cleanup(h.Close)

	// A card that did not ask: recorded, nothing for the engine, no launch.
	if err := h.Action("plain", "later"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-launched:
		t.Fatal("a card that asked for no report started the engine")
	case <-time.After(200 * time.Millisecond):
	}
	// The card that asked: kept for the engine, which is started for it.
	if err := h.Action("confirm:p1", "confirm"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-launched:
	case <-time.After(5 * time.Second):
		t.Fatal("the engine was not started to hear of the click")
	}
	// Stored, so a restart of the sidecar still has it.
	st, err := loadState(dir)
	if err != nil || len(st.Settled) != 1 || st.Settled[0].MessageID != "confirm:p1" || st.Settled[0].ActionID != "confirm" || st.Settled[0].Kind != "confirm" {
		t.Fatalf("stored settlements %+v, %v", st.Settled, err)
	}
	// The card is answered: another button of it changes nothing and is not reported.
	if err := h.Action("confirm:p1", "reject"); err != nil {
		t.Fatal(err)
	}
	h.mu.Lock()
	n, answered := len(h.st.Settled), h.st.Cards["confirm:p1"].Answered
	h.mu.Unlock()
	if n != 1 || answered != "confirm" {
		t.Fatalf("after a second click: %d settlements, answered %q", n, answered)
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

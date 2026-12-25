package host

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/yiyiSmallti/precinct-dovetail/sdk/alcove-plugin-go/jsonrpc"
)

func adoptHost(t *testing.T, adopt func(context.Context, CardAdopt) (json.RawMessage, error), check func(context.Context, string, CardCheck) (json.RawMessage, error)) *Host {
	t.Helper()
	dir := t.TempDir()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	h, err := New(Config{BotDir: dir, Listener: ln, Endpoint: ln.Addr().String(), BotID: "bot1",
		Launch: func(context.Context, map[string]string) error { return nil },
		Post:   func(context.Context, Item) error { return nil },
		CreateCard: func(context.Context, CardDraft) (json.RawMessage, error) {
			return json.RawMessage(`{"card":{"id":"c1","state":"queued"}}`), nil
		},
		AdoptCard: adopt, CardCheck: check,
		UpdateCard: func(context.Context, CardSync) error { return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h.Close)
	return h
}

// card_create's new fields reach Alcove's cards.create as camelCase fields.
func TestCardCreatePassesAcceptanceFields(t *testing.T) {
	var got CardDraft
	h := adoptHost(t, nil, nil)
	h.cfg.CreateCard = func(_ context.Context, d CardDraft) (json.RawMessage, error) {
		got = d
		return json.RawMessage(`{"card":{"id":"c1","state":"queued"}}`), nil
	}
	raw := json.RawMessage(`{"title":"修导航","assignee":"bot1","doneMeans":"窄屏下菜单能展开","userWords":"菜单折不起来","needs":["c0"]}`)
	if _, err := h.createCard(context.Background(), raw); err != nil {
		t.Fatal(err)
	}
	if got.DoneMeans != "窄屏下菜单能展开" || got.UserWords != "菜单折不起来" || len(got.Needs) != 1 || got.Needs[0] != "c0" {
		t.Fatalf("create card draft %+v", got)
	}
}

// card.check fills by from the host's bot (never the model) and forwards an
// unadopted card to Alcove's cards.check.
func TestCardCheckFillsByFromHost(t *testing.T) {
	var got CardCheck
	h := adoptHost(t, nil, func(_ context.Context, by string, c CardCheck) (json.RawMessage, error) {
		c.By = by
		got = c
		return json.RawMessage(`{"ok":true}`), nil
	})
	raw := json.RawMessage(`{"cardId":"card-1","verdict":"return","note":"还差窄屏截图"}`)
	if _, err := h.checkCardFromEngine(raw); err != nil {
		t.Fatal(err)
	}
	if got.ID != "card-1" || got.By != "bot:bot1" || got.Verdict != "return" || got.Note != "还差窄屏截图" {
		t.Fatalf("cards.check %+v", got)
	}
	h.cfg.BotID = ""
	got = CardCheck{}
	if _, err := h.checkCardFromEngine(raw); err != nil {
		t.Fatal(err)
	}
	if got.By != "index" {
		t.Fatalf("Index check by %q", got.By)
	}
	if _, err := h.checkCardFromEngine(json.RawMessage(`{"cardId":"card-1","verdict":"maybe","note":"x"}`)); err == nil {
		t.Fatal("invalid verdict accepted")
	}
}

// onCardCheck becomes one human:false Trigger with all review facts, deduped
// by cardId+round across a restart, and never authorizes work.
func TestCardCheckNoticeDedupeAndRestart(t *testing.T) {
	dir := t.TempDir()
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	h, err := New(Config{BotDir: dir, Listener: ln, Endpoint: ln.Addr().String(),
		Launch: func(context.Context, map[string]string) error { return nil },
		Post:   func(context.Context, Item) error { return nil }})
	if err != nil {
		t.Fatal(err)
	}
	notice := CardCheckNotice{Bot: "index", CardID: "c1", Round: 2, Title: "修导航", Body: "窄屏菜单",
		DoneMeans: "菜单能展开", UserWords: "菜单折不起来", Deliverable: json.RawMessage(`{"kind":"answer","text":"已修复"}`),
		Checks: json.RawMessage(`[{"round":1,"verdict":"return","by":"index","note":"还是折不起来"}]`)}
	if err := h.CardAcceptanceRequest(notice); err != nil {
		t.Fatal(err)
	}
	if err := h.CardAcceptanceRequest(notice); err != nil {
		t.Fatal(err)
	}
	h.mu.Lock()
	if len(h.st.Backlog) != 1 {
		h.mu.Unlock()
		t.Fatalf("backlog %d", len(h.st.Backlog))
	}
	tr := h.st.Backlog[0]
	h.mu.Unlock()
	if tr.Human || tr.Meta["cardCheck"] != true || tr.Meta["card"] != "c1" || tr.Meta["round"] != 2 {
		t.Fatalf("trigger %+v", tr)
	}
	for _, want := range []string{"标题：修导航", "完成标准：菜单能展开", "用户原话：菜单折不起来", "成果：answer；已修复", "还是折不起来", "不是人发的话"} {
		if !strings.Contains(tr.Text, want) {
			t.Fatalf("trigger text missing %q: %s", want, tr.Text)
		}
	}
	h.Close()
	st, err := loadState(dir)
	if err != nil || len(st.Backlog) != 1 || st.Inputs["card-check:c1:2"].IsZero() {
		t.Fatalf("persisted state %+v, %v", st, err)
	}
	// Restart: the same cardId+round is still a duplicate.
	ln2, _ := net.Listen("tcp", "127.0.0.1:0")
	h2, err := New(Config{BotDir: dir, Listener: ln2, Endpoint: ln2.Addr().String(),
		Launch: func(context.Context, map[string]string) error { return nil },
		Post:   func(context.Context, Item) error { return nil }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h2.Close)
	if err := h2.CardAcceptanceRequest(notice); err != nil {
		t.Fatal(err)
	}
	h2.mu.Lock()
	if len(h2.st.Backlog) != 1 {
		h2.mu.Unlock()
		t.Fatalf("replayed notice added a trigger: %d", len(h2.st.Backlog))
	}
	h2.mu.Unlock()
	// Another round is a new check request.
	notice.Round = 3
	if err := h2.CardAcceptanceRequest(notice); err != nil {
		t.Fatal(err)
	}
	h2.mu.Lock()
	defer h2.mu.Unlock()
	if len(h2.st.Backlog) != 2 {
		t.Fatalf("new round not queued: %d", len(h2.st.Backlog))
	}
}

// A directly accepted Index Ticket is adopted once as a card; card_check is
// accepted only while waiting for her check (or after ask + the person's
// answer), a replayed done of the same Assignment never makes a second round,
// and pass reports done with her conclusion.
func TestAdoptTicketCardLifecycleAndSelfCheck(t *testing.T) {
	var adopts []CardAdopt
	h := adoptHost(t, func(_ context.Context, a CardAdopt) (json.RawMessage, error) {
		adopts = append(adopts, a)
		return json.RawMessage(`{"card":{"id":"card-adopted","state":"running"}}`), nil
	}, func(context.Context, string, CardCheck) (json.RawMessage, error) {
		t.Fatal("adopted card.check must not be forwarded to cards.check")
		return nil, nil
	})
	change := func(q TicketChanged) {
		raw, _ := json.Marshal(map[string]any{"ticket": q})
		h.ticketChanged(raw)
	}
	base := TicketChanged{ID: "tk1", Title: "修回归", DoneMeans: "回归用例通过", UserWords: "修一下回归", Executor: "dsh", State: "running",
		Attempts: []TicketAttempt{{ID: "a1", State: "running"}}}
	change(base)
	if len(adopts) != 1 || adopts[0].By != "bot:bot1" || adopts[0].Key != "tk1" || adopts[0].Title != "修回归" ||
		adopts[0].DoneMeans != "回归用例通过" || adopts[0].UserWords != "修一下回归" || adopts[0].Executor != "dsh" {
		t.Fatalf("adopts %+v", adopts)
	}
	h.mu.Lock()
	if h.st.TicketModes["tk1"] != "card" || h.st.AdoptedCards["card-adopted"] != "tk1" || len(h.st.Backlog) != 0 {
		h.mu.Unlock()
		t.Fatal("adoption state missing")
	}
	sync := h.st.CardPush["card-adopted"]
	h.mu.Unlock()
	if sync.ID != "card-adopted" || sync.State != "running" {
		t.Fatalf("initial card update %+v", sync)
	}
	// Still running: card_check is refused with the state.
	if _, err := h.checkCardFromEngine(json.RawMessage(`{"cardId":"card-adopted","verdict":"pass","note":"先过了"}`)); err == nil || !strings.Contains(err.Error(), "still running") {
		t.Fatalf("running check error %v", err)
	}
	// Repeated ticket.changed never adopts again.
	change(base)
	if len(adopts) != 1 {
		t.Fatalf("adopted twice: %d", len(adopts))
	}
	// Executor says done: not done. Card waits and the Index gets a check Trigger.
	done := base
	done.State = "done"
	done.Deliverable = json.RawMessage(`{"kind":"answer","text":"已修复"}`)
	change(done)
	h.mu.Lock()
	if len(h.st.Backlog) != 1 || !strings.Contains(h.st.Backlog[0].Text, "已修复") || !strings.Contains(h.st.Backlog[0].Text, "回归用例通过") {
		h.mu.Unlock()
		t.Fatalf("review trigger %+v", h.st.Backlog)
	}
	sync = h.st.CardPush["card-adopted"]
	h.mu.Unlock()
	if sync.State != "waiting" {
		t.Fatalf("card after executor done is %q, want waiting for check", sync.State)
	}
	// Asking the person keeps it waiting; replaying the same done assignment
	// must not create another acceptance request.
	if _, err := h.checkCardFromEngine(json.RawMessage(`{"cardId":"card-adopted","verdict":"ask","note":"要保留旧入口吗？"}`)); err != nil {
		t.Fatal(err)
	}
	change(done)
	h.mu.Lock()
	if len(h.st.Backlog) != 1 {
		h.mu.Unlock()
		t.Fatalf("replayed done added trigger: %d", len(h.st.Backlog))
	}
	sync = h.st.CardPush["card-adopted"]
	h.mu.Unlock()
	if sync.State != "waiting" || sync.Question != "要保留旧入口吗？" {
		t.Fatalf("ask update %+v", sync)
	}
	// While waiting for the person's answer, check is refused.
	if _, err := h.checkCardFromEngine(json.RawMessage(`{"cardId":"card-adopted","verdict":"pass","note":"我先过了"}`)); err == nil || !strings.Contains(err.Error(), "waiting for the person") {
		t.Fatalf("check before person's answer: %v", err)
	}
	// The person answers on the card; now pass is accepted with the conclusion in note.
	if err := h.AdoptedCardAnswer("card-adopted", "ans-1", "保留"); err != nil {
		t.Fatal(err)
	}
	if _, err := h.checkCardFromEngine(json.RawMessage(`{"cardId":"card-adopted","verdict":"pass","note":"窄屏已验证，通过"}`)); err != nil {
		t.Fatal(err)
	}
	h.mu.Lock()
	sync = h.st.CardPush["card-adopted"]
	h.mu.Unlock()
	if sync.State != "done" || sync.Note != "窄屏已验证，通过" {
		t.Fatalf("pass update %+v", sync)
	}
	if _, err := h.checkCardFromEngine(json.RawMessage(`{"cardId":"card-adopted","verdict":"pass","note":"再来"}`)); err == nil || !strings.Contains(err.Error(), "already done") {
		t.Fatalf("accepted card accepted check again: %v", err)
	}
}

// A return queues a durable acceptance-return for the Ticket; after the
// executor redoes it, the new Assignment is a new acceptance round. The third
// return becomes ask for the person (not an error), and an engine refusal
// turns into ask with the reason.
func TestAdoptedReturnReopensAndThirdBecomesAsk(t *testing.T) {
	h := adoptHost(t, func(_ context.Context, a CardAdopt) (json.RawMessage, error) {
		return json.RawMessage(`{"card":{"id":"card-r","state":"running"}}`), nil
	}, nil)
	change := func(q TicketChanged) {
		raw, _ := json.Marshal(map[string]any{"ticket": q})
		h.ticketChanged(raw)
	}
	change(TicketChanged{ID: "tk", Title: "活", State: "running", Attempts: []TicketAttempt{{ID: "a1", State: "running"}}})
	done := func(id string) TicketChanged {
		return TicketChanged{ID: "tk", Title: "活", State: "done", Attempts: []TicketAttempt{{ID: id, State: "ended"}},
			Deliverable: json.RawMessage(`{"kind":"answer","text":"做了"}`)}
	}
	change(done("a1"))
	if _, err := h.checkCardFromEngine(json.RawMessage(`{"cardId":"card-r","verdict":"return","note":"还差窄屏"}`)); err != nil {
		t.Fatal(err)
	}
	h.mu.Lock()
	if len(h.st.CardReturns) != 1 || h.st.CardReturns[0].TicketID != "tk" || h.st.CardReturns[0].Text != "还差窄屏" ||
		h.st.CardReturns[0].ID != "card-return:card-r:1:1" {
		h.mu.Unlock()
		t.Fatalf("card returns %+v", h.st.CardReturns)
	}
	sync := h.st.CardPush["card-r"]
	h.mu.Unlock()
	if sync.State != "running" || !strings.Contains(sync.Note, "还差窄屏") {
		t.Fatalf("return card update %+v", sync)
	}
	// While reworking (or after the old done replay) check is refused.
	if _, err := h.checkCardFromEngine(json.RawMessage(`{"cardId":"card-r","verdict":"pass","note":"通过"}`)); err == nil || !strings.Contains(err.Error(), "still running") {
		t.Fatalf("check while reworking: %v", err)
	}
	// The same completed Assignment cannot start another round.
	change(done("a1"))
	h.mu.Lock()
	if len(h.st.Backlog) != 1 {
		h.mu.Unlock()
		t.Fatalf("replayed done made another review: %d", len(h.st.Backlog))
	}
	h.mu.Unlock()
	// Simulate the engine reopening and the executor finishing again (a2).
	change(TicketChanged{ID: "tk", Title: "活", State: "running", Attempts: []TicketAttempt{{ID: "a1", State: "ended"}, {ID: "a2", State: "running"}}})
	change(done("a2"))
	h.mu.Lock()
	if len(h.st.Backlog) != 2 || h.st.Backlog[1].ID != "card-check-card-r-2" || !strings.Contains(h.st.Backlog[1].Text, "还差窄屏") {
		h.mu.Unlock()
		t.Fatalf("second round trigger %+v", h.st.Backlog)
	}
	h.mu.Unlock()
	if _, err := h.checkCardFromEngine(json.RawMessage(`{"cardId":"card-r","verdict":"return","note":"还是不行"}`)); err != nil {
		t.Fatal(err)
	}
	// Third round: the third return becomes ask, not an error.
	change(TicketChanged{ID: "tk", Title: "活", State: "running", Attempts: []TicketAttempt{{ID: "a2", State: "ended"}, {ID: "a3", State: "running"}}})
	change(done("a3"))
	if _, err := h.checkCardFromEngine(json.RawMessage(`{"cardId":"card-r","verdict":"return","note":"第三次问题"}`)); err != nil {
		t.Fatalf("third return: %v", err)
	}
	h.mu.Lock()
	if len(h.st.CardReturns) != 2 {
		h.mu.Unlock()
		t.Fatalf("third return queued a rework: %d", len(h.st.CardReturns))
	}
	at := h.st.AdoptedTickets["tk"]
	sync = h.st.CardPush["card-r"]
	h.mu.Unlock()
	if !at.Asked || at.AwaitingCheck || sync.State != "waiting" || sync.Question != "第三次问题" {
		t.Fatalf("third return should ask the person: at=%+v sync=%+v", at, sync)
	}
	// An engine refusal of a queued return becomes ask for the person.
	h.mu.Lock()
	h.cardReturnRefusedLocked("card-return:card-r:1:1", "the ticket was stopped by the person")
	at = h.st.AdoptedTickets["tk"]
	sync = h.st.CardPush["card-r"]
	h.mu.Unlock()
	if !at.Asked || !strings.Contains(sync.Question, "退回没有送到执行者") || !strings.Contains(sync.Question, "stopped by the person") {
		t.Fatalf("refused return: at=%+v sync=%+v", at, sync)
	}
}

// cards.adopt failing temporarily is persisted and retried by the pump with
// the latest ticket state; once it succeeds an old panel row is removed.
func TestAdoptTemporaryFailureRetriesLatestAndRemovesPanelRow(t *testing.T) {
	dir := t.TempDir()
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	now := time.Now()
	tries := 0
	var removed []string
	var got CardAdopt
	h, err := New(Config{BotDir: dir, Listener: ln, Endpoint: ln.Addr().String(), Now: func() time.Time { return now },
		Launch:     func(context.Context, map[string]string) error { return nil },
		Post:       func(context.Context, Item) error { return nil },
		UpdateCard: func(context.Context, CardSync) error { return nil },
		AdoptCard: func(_ context.Context, a CardAdopt) (json.RawMessage, error) {
			tries++
			if tries < 3 {
				return nil, errors.New("temporary board failure")
			}
			got = a
			return json.RawMessage(`{"card":{"id":"card-retry","state":"running"}}`), nil
		},
		RemovePanelTask: func(_ context.Context, id string) error { removed = append(removed, id); return nil },
		UpsertPanelTask: func(context.Context, PanelTask) error {
			t.Fatal("temporary adopt failure fell back to panel")
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h.Close)
	h.mu.Lock()
	h.panelRows = map[string]*panelRow{"tkR": {row: PanelTask{ID: "tkR"}}}
	h.mu.Unlock()
	change := func(q TicketChanged) {
		raw, _ := json.Marshal(map[string]any{"ticket": q})
		h.ticketChanged(raw)
	}
	change(TicketChanged{ID: "tkR", Title: "重试", Executor: "dsh", State: "running"})
	h.mu.Lock()
	if h.st.PendingAdopts["tkR"] == nil || h.st.TicketModes["tkR"] != "" {
		h.mu.Unlock()
		t.Fatalf("temporary failure not kept: %+v", h.st.PendingAdopts)
	}
	h.mu.Unlock()
	// A newer state arrives while retrying; the latest must win.
	change(TicketChanged{ID: "tkR", Title: "重试", Executor: "dsh", State: "waiting", Question: "等谁？"})
	h.mu.Lock()
	if h.st.PendingAdopts["tkR"].Ticket.State != "waiting" {
		h.mu.Unlock()
		t.Fatal("pending adopt did not keep latest state")
	}
	// Persisted across restart.
	st, err := loadState(dir)
	if err != nil || st.PendingAdopts["tkR"] == nil || st.PendingAdopts["tkR"].Ticket.State != "waiting" {
		t.Fatalf("persisted pending adopt %+v, %v", st, err)
	}
	h.mu.Unlock()
	// First retry fails and backs off; advance the clock and retry succeeds.
	h.step()
	if err := waitUntil(func() bool { h.mu.Lock(); defer h.mu.Unlock(); return !h.pushingAdopts && tries == 2 }); err != nil {
		t.Fatal(err)
	}
	h.mu.Lock()
	if h.adoptRetry.IsZero() {
		h.mu.Unlock()
		t.Fatal("failed retry did not back off")
	}
	now = h.adoptRetry.Add(time.Millisecond)
	h.mu.Unlock()
	h.step()
	if err := waitUntil(func() bool { h.mu.Lock(); defer h.mu.Unlock(); return !h.pushingAdopts && tries >= 3 }); err != nil {
		t.Fatal(err)
	}
	h.mu.Lock()
	at := h.st.AdoptedTickets["tkR"]
	sync := h.st.CardPush["card-retry"]
	if at == nil || h.st.TicketModes["tkR"] != "card" || h.st.PendingAdopts["tkR"] != nil || at.CardID != "card-retry" {
		h.mu.Unlock()
		t.Fatalf("adopt after retry: at=%+v mode=%q pending=%v", at, h.st.TicketModes["tkR"], h.st.PendingAdopts["tkR"])
	}
	h.mu.Unlock()
	if got.Title != "重试" || sync.State != "waiting" || sync.Question != "等谁？" {
		t.Fatalf("latest state not applied: req=%+v sync=%+v", got, sync)
	}
	if len(removed) != 1 || removed[0] != "tkR" {
		t.Fatalf("old panel row not removed: %v", removed)
	}
}

// A host without cards.adopt keeps the old task panel, and the choice is
// persisted so an upgraded host later keeps finishing that old Ticket the
// old way.
func TestAdoptUnsupportedFallsBackToPanelAndStays(t *testing.T) {
	dir := t.TempDir()
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	panelCalls, adoptCalls := 0, 0
	h, err := New(Config{BotDir: dir, Listener: ln, Endpoint: ln.Addr().String(),
		Launch:     func(context.Context, map[string]string) error { return nil },
		Post:       func(context.Context, Item) error { return nil },
		UpdateCard: func(context.Context, CardSync) error { return nil },
		AdoptCard: func(context.Context, CardAdopt) (json.RawMessage, error) {
			adoptCalls++
			return nil, jsonrpc.Errorf(jsonrpc.CodeMethodNotFound, "unknown method cards.adopt")
		},
		UpsertPanelTask: func(context.Context, PanelTask) error { panelCalls++; return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	change := func(h *Host, q TicketChanged) {
		raw, _ := json.Marshal(map[string]any{"ticket": q})
		h.ticketChanged(raw)
	}
	tk := TicketChanged{ID: "old", Title: "老任务", Executor: "dsh", State: "running"}
	change(h, tk)
	if panelCalls != 1 || adoptCalls != 1 {
		t.Fatalf("panel %d adopt %d", panelCalls, adoptCalls)
	}
	change(h, tk)
	if adoptCalls != 1 {
		t.Fatalf("old host ticket retried adopt: %d", adoptCalls)
	}
	h.Close()
	// Restart with a host that now supports cards.adopt: the old Ticket
	// keeps the panel path, a new Ticket adopts.
	st, err := loadState(dir)
	if err != nil || st.TicketModes["old"] != "panel" {
		t.Fatalf("persisted mode %+v, %v", st, err)
	}
	ln2, _ := net.Listen("tcp", "127.0.0.1:0")
	adoptCalls = 0
	panelCalls = 0
	h2, err := New(Config{BotDir: dir, Listener: ln2, Endpoint: ln2.Addr().String(),
		Launch:     func(context.Context, map[string]string) error { return nil },
		Post:       func(context.Context, Item) error { return nil },
		UpdateCard: func(context.Context, CardSync) error { return nil },
		AdoptCard: func(context.Context, CardAdopt) (json.RawMessage, error) {
			adoptCalls++
			return json.RawMessage(`{"card":{"id":"card-new","state":"running"}}`), nil
		},
		UpsertPanelTask: func(context.Context, PanelTask) error { panelCalls++; return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h2.Close)
	change(h2, tk)
	if adoptCalls != 0 || panelCalls != 1 {
		t.Fatalf("old ticket after upgrade: adopt %d panel %d", adoptCalls, panelCalls)
	}
	tk2 := TicketChanged{ID: "new", Title: "新任务", Executor: "dsh", State: "running"}
	change(h2, tk2)
	if adoptCalls != 1 || panelCalls != 1 {
		t.Fatalf("new ticket after upgrade: adopt %d panel %d", adoptCalls, panelCalls)
	}
}

// A Ticket already running in an older sidecar's state keeps the old task
// panel after upgrade, even when the new host supports cards.adopt.
func TestPreUpgradeRunningTicketStaysOnPanel(t *testing.T) {
	dir := t.TempDir()
	// State written by an older sidecar: a local task for a running Ticket,
	// with no TicketModes map at all.
	old := &state{Tasks: map[string]*localTask{"a1": {ID: "a1", TicketID: "old-running", State: "running", At: time.Now()}}}
	if err := old.save(dir, time.Now()); err != nil {
		t.Fatal(err)
	}
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	adopts, panels := 0, 0
	h, err := New(Config{BotDir: dir, Listener: ln, Endpoint: ln.Addr().String(),
		Launch:     func(context.Context, map[string]string) error { return nil },
		Post:       func(context.Context, Item) error { return nil },
		UpdateCard: func(context.Context, CardSync) error { return nil },
		AdoptCard: func(context.Context, CardAdopt) (json.RawMessage, error) {
			adopts++
			return json.RawMessage(`{"card":{"id":"c","state":"running"}}`), nil
		},
		UpsertPanelTask: func(context.Context, PanelTask) error { panels++; return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h.Close)
	raw, _ := json.Marshal(map[string]any{"ticket": TicketChanged{ID: "old-running", Title: "旧任务", State: "running"}})
	h.ticketChanged(raw)
	if adopts != 0 || panels != 1 {
		t.Fatalf("pre-upgrade ticket: adopt %d panel %d", adopts, panels)
	}
}

// A Ticket the older sidecar showed as a panel row without a local task (awaiting start, planned, or running
// elsewhere) has no Tasks entry to mark it "panel": after the upgrade it becomes a card, and the old panel row is
// removed so the board never shows both. One that has no row to remove adopts without a removal.
func TestPreUpgradePanelRowWithoutTaskBecomesCardAndRowIsRemoved(t *testing.T) {
	dir := t.TempDir()
	// An older sidecar's state with no task for the Ticket: nothing records that a row was pushed.
	old := &state{Tasks: map[string]*localTask{}}
	if err := old.save(dir, time.Now()); err != nil {
		t.Fatal(err)
	}
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	adopts, panels := 0, 0
	var removed []string
	h, err := New(Config{BotDir: dir, Listener: ln, Endpoint: ln.Addr().String(),
		Launch:     func(context.Context, map[string]string) error { return nil },
		Post:       func(context.Context, Item) error { return nil },
		UpdateCard: func(context.Context, CardSync) error { return nil },
		AdoptCard: func(context.Context, CardAdopt) (json.RawMessage, error) {
			adopts++
			return json.RawMessage(`{"card":{"id":"c-old-row","state":"running"}}`), nil
		},
		RemovePanelTask: func(_ context.Context, id string) error { removed = append(removed, id); return nil },
		UpsertPanelTask: func(context.Context, PanelTask) error { panels++; return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h.Close)
	// The row the older sidecar pushed is still on Alcove's panel; the engine replays the open Ticket after the handshake.
	raw, _ := json.Marshal(map[string]any{"ticket": TicketChanged{ID: "old-row", Title: "旧面板行", State: "running"}})
	h.ticketChanged(raw)
	h.mu.Lock()
	mode, card := h.st.TicketModes["old-row"], h.st.AdoptedCards["c-old-row"]
	h.mu.Unlock()
	if adopts != 1 || panels != 0 || mode != "card" || card != "old-row" {
		t.Fatalf("pre-upgrade row without a task: adopt %d panel %d mode %q card %q", adopts, panels, mode, card)
	}
	if len(removed) != 1 || removed[0] != "old-row" {
		t.Fatalf("the old panel row was not removed: %v", removed)
	}
	// A Ticket with no old row (born after the upgrade) adopts without a removal.
	removed = nil
	raw, _ = json.Marshal(map[string]any{"ticket": TicketChanged{ID: "new-row", Title: "新票", State: "running"}})
	h.ticketChanged(raw)
	if adopts != 2 || len(removed) != 1 || removed[0] != "new-row" {
		t.Fatalf("new ticket: adopt %d removed %v (the removal is idempotent on Alcove's side)", adopts, removed)
	}
}

// A crash between recording the acceptance round and storing its request leaves a card AwaitingCheck with no request in
// Inputs: at start (the engine resends no finished Ticket) and on a replay of the same done, the request is made again,
// once; a round whose request was stored is not asked again.
func TestLostCardCheckRequestIsRemadeOnceAtStartAndOnReplay(t *testing.T) {
	dir := t.TempDir()
	// State as a crash between the two saves leaves it: the round recorded, no request stored.
	lost := &state{Inputs: map[string]time.Time{}, AdoptedCards: map[string]string{"card-lost": "tk-lost", "card-kept": "tk-kept"},
		TicketModes: map[string]string{"tk-lost": "card", "tk-kept": "card"},
		AdoptedTickets: map[string]*adoptedTicket{
			"tk-lost": {CardID: "card-lost", TicketID: "tk-lost", Title: "丢请求", State: "done", Round: 1, AwaitingCheck: true, ReviewAssignment: "a-lost"},
			"tk-kept": {CardID: "card-kept", TicketID: "tk-kept", Title: "有请求", State: "done", Round: 1, AwaitingCheck: true, ReviewAssignment: "a-kept"},
		}}
	lost.Inputs["card-check:card-kept:1"] = time.Now()
	if err := lost.save(dir, time.Now()); err != nil {
		t.Fatal(err)
	}
	adopts := 0
	h, err := New(Config{BotDir: dir, BotID: "bot1", Listener: mustListen(t), Endpoint: "x",
		Launch: func(context.Context, map[string]string) error { return nil },
		Post:   func(context.Context, Item) error { return nil },
		AdoptCard: func(context.Context, CardAdopt) (json.RawMessage, error) {
			adopts++
			return json.RawMessage(`{"card":{"id":"x","state":"running"}}`), nil
		},
		UpdateCard: func(context.Context, CardSync) error { return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h.Close)
	h.requeueCardChecks()
	h.mu.Lock()
	backlog := len(h.st.Backlog)
	_, lostAsked := h.st.Inputs["card-check:card-lost:1"]
	h.mu.Unlock()
	if backlog != 1 || !lostAsked || h.st.AdoptedTickets["tk-lost"] == nil {
		t.Fatalf("start: backlog %d, lost asked %v", backlog, lostAsked)
	}
	if h.st.Backlog[0].ID != "card-check-card-lost-1" {
		t.Fatalf("wrong request remade: %+v", h.st.Backlog[0])
	}
	// Asking again at start (a second restart without a crash) adds nothing.
	h.requeueCardChecks()
	h.mu.Lock()
	backlog = len(h.st.Backlog)
	h.mu.Unlock()
	if backlog != 1 || adopts != 0 {
		t.Fatalf("second start: backlog %d adopts %d", backlog, adopts)
	}
	// The same done replayed while the round waits for the check remakes a lost request, and only a lost one.
	raw, _ := json.Marshal(map[string]any{"ticket": TicketChanged{ID: "tk-kept", Title: "有请求", State: "done", Attempts: []TicketAttempt{{ID: "a-kept", State: "ended"}}}})
	h.ticketChanged(raw)
	h.mu.Lock()
	backlog = len(h.st.Backlog)
	h.mu.Unlock()
	if backlog != 1 {
		t.Fatalf("a stored request was asked again on replay: %d", backlog)
	}
	// A round whose request was never stored, replayed: made once, then never twice.
	h.mu.Lock()
	delete(h.st.Inputs, "card-check:card-lost:1")
	h.st.Backlog = nil
	h.mu.Unlock()
	raw, _ = json.Marshal(map[string]any{"ticket": TicketChanged{ID: "tk-lost", Title: "丢请求", State: "done", Attempts: []TicketAttempt{{ID: "a-lost", State: "ended"}}}})
	h.ticketChanged(raw)
	h.ticketChanged(raw)
	h.mu.Lock()
	backlog = len(h.st.Backlog)
	h.mu.Unlock()
	if backlog != 1 {
		t.Fatalf("replayed done with a lost request: backlog %d, want 1", backlog)
	}
}

func mustListen(t *testing.T) net.Listener {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	return ln
}

// An adopted card's answer and cancel are routed back to its Ticket.
func TestAdoptedCardAnswerAndStop(t *testing.T) {
	h := adoptHost(t, func(_ context.Context, a CardAdopt) (json.RawMessage, error) {
		return json.RawMessage(`{"card":{"id":"card-a","state":"running"}}`), nil
	}, nil)
	raw, _ := json.Marshal(map[string]any{"ticket": TicketChanged{ID: "tk-a", Title: "活", State: "running"}})
	h.ticketChanged(raw)
	if err := h.AdoptedCardAnswer("card-a", "ans-1", "用旧入口"); err != nil {
		t.Fatal(err)
	}
	h.mu.Lock()
	n := len(h.st.Backlog)
	tr := h.st.Backlog[0]
	h.mu.Unlock()
	if n != 1 || tr.ID != "card-card-a-a-ans-1" || !tr.Human || tr.Meta["answer"] != "ans-1" {
		t.Fatalf("answer trigger %+v", tr)
	}
	if id, ok := h.AdoptedTicketOfCard("card-a"); !ok || id != "tk-a" {
		t.Fatalf("adopted ticket %q %v", id, ok)
	}
}

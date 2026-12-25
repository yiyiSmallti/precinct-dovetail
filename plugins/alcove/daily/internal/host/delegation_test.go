package host

import (
	"context"
	"encoding/json"
	"net"
	"strings"
	"testing"
)

// T19: the host's word that work a card delegated came to an end (an
// onCardAnswer whose id starts "h-") is a Trigger that is no person's:
// human:false, the card as its actor, meta.cardResult, the text saying so.
// A person's answer keeps its shape as before; either is taken once, and
// the dedupe survives a restart.

func cardHost(t *testing.T, dir string) *Host {
	t.Helper()
	if dir == "" {
		dir = t.TempDir()
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	h, err := New(Config{BotDir: dir, Listener: ln, Endpoint: ln.Addr().String(), BotID: "bot1",
		Launch:     func(context.Context, map[string]string) error { return nil },
		Post:       func(context.Context, Item) error { return nil },
		UpdateCard: func(context.Context, CardSync) error { return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h.Close)
	return h
}

func TestCardAnswerHostWordIsNotAPersons(t *testing.T) {
	h := cardHost(t, "")
	if err := h.CardAssigned("A", "季度报告", "正文", "bot:peer"); err != nil {
		t.Fatal(err)
	}
	// A person's answer on the card: as before.
	if err := h.CardAnswer("A", "u-1", "保留旧入口"); err != nil {
		t.Fatal(err)
	}
	// The host's word about delegated work.
	if err := h.CardAnswer("A", "h-1", "「做图表」做完了，验收通过"); err != nil {
		t.Fatal(err)
	}
	// The same word again is a duplicate; a different one is new.
	if err := h.CardAnswer("A", "h-1", "「做图表」做完了，验收通过"); err != nil {
		t.Fatal(err)
	}
	h.mu.Lock()
	backlog := append([]Trigger(nil), h.st.Backlog...)
	h.mu.Unlock()
	// The card's own Trigger (card-A) comes first.
	if len(backlog) != 3 {
		t.Fatalf("backlog %d, want the card, the person's answer and the host's word", len(backlog))
	}
	person, host := backlog[1], backlog[2]
	if person.Human != true || string(person.Actor) != string(owner) || person.Meta["cardResult"] != nil || person.Text != "保留旧入口" {
		t.Fatalf("a person's answer changed shape: %+v", person)
	}
	var actor map[string]string
	_ = json.Unmarshal(host.Actor, &actor)
	if host.ID != "card-A-a-h-1" || host.Human || len(actor) != 2 || actor["source"] != "card" || actor["id"] != "A" ||
		host.Meta["card"] != "A" || host.Meta["answer"] != "h-1" || host.Meta["cardResult"] != true {
		t.Fatalf("host word trigger %+v", host)
	}
	for _, want := range []string{"派出去的活有结果了", "不是主人说的话", "不是授权", "「做图表」做完了，验收通过"} {
		if !strings.Contains(host.Text, want) {
			t.Fatalf("host word text missing %q: %s", want, host.Text)
		}
	}
	if host.Threads[0] != cardThread("A") || person.Threads[0] != cardThread("A") {
		t.Fatalf("words not on the card's thread: %+v %+v", host.Threads, person.Threads)
	}
	// The Trigger is shaped for the wire: the engine reads the marker.
	raw, _ := json.Marshal(host)
	var onWire struct {
		Human bool           `json:"human"`
		Meta  map[string]any `json:"meta"`
	}
	if err := json.Unmarshal(raw, &onWire); err != nil || onWire.Human || onWire.Meta["cardResult"] != true {
		t.Fatalf("on the wire %+v %v", onWire, err)
	}
}

func TestCardAnswerHostWordSurvivesRestartAndIgnoresStoppedCard(t *testing.T) {
	dir := t.TempDir()
	h := cardHost(t, dir)
	if err := h.CardAssigned("A", "季度报告", "", ""); err != nil {
		t.Fatal(err)
	}
	if err := h.CardAnswer("A", "h-1", "做完了"); err != nil {
		t.Fatal(err)
	}
	// The card is taken away: a word about it is dropped, not queued.
	if err := h.CardStopped("A", "改派了"); err != nil {
		t.Fatal(err)
	}
	if err := h.CardAnswer("A", "h-2", "做完了"); err != nil {
		t.Fatal(err)
	}
	// CardStopped drops what was not handed on the card's thread yet, the
	// first word with it: the card is someone else's now.
	h.mu.Lock()
	before := len(h.st.Backlog)
	h.mu.Unlock()
	if before != 0 {
		t.Fatalf("backlog after stop %d", before)
	}
	// The card comes back in a new round; the word already recorded is still
	// a duplicate (the host says each outcome once), a new one is taken.
	if err := h.CardAssigned("A", "季度报告", "", ""); err != nil {
		t.Fatal(err)
	}
	if err := h.CardAnswer("A", "h-1", "做完了"); err != nil {
		t.Fatal(err)
	}
	if err := h.CardAnswer("A", "h-2", "图表也做完了"); err != nil {
		t.Fatal(err)
	}
	h.Close()
	// Restart: the new word is still queued for the engine, and its id is
	// still a duplicate.
	h2 := cardHost(t, dir)
	if err := h2.CardAnswer("A", "h-2", "图表也做完了"); err != nil {
		t.Fatal(err)
	}
	h2.mu.Lock()
	defer h2.mu.Unlock()
	if len(h2.st.Backlog) != 2 || h2.st.Backlog[1].ID != "card-A-a-h-2" || h2.st.Backlog[1].Human || h2.st.Inputs["card-answer:A:h-2"].IsZero() {
		t.Fatalf("after restart backlog %+v inputs %+v", h2.st.Backlog, h2.st.Inputs["card-answer:A:h-2"])
	}
}

// An adopted card's h- word answers no ask and is no person's either.
func TestAdoptedCardAnswerHostWordAnswersNoAsk(t *testing.T) {
	h := adoptHost(t, func(_ context.Context, a CardAdopt) (json.RawMessage, error) {
		return json.RawMessage(`{"card":{"id":"card-adopted","state":"running"}}`), nil
	}, nil)
	change := func(q TicketChanged) {
		raw, _ := json.Marshal(map[string]any{"ticket": q})
		h.ticketChanged(raw)
	}
	change(TicketChanged{ID: "tk1", Title: "修回归", State: "done", Attempts: []TicketAttempt{{ID: "a1", State: "ended"}}})
	if _, err := h.checkCardFromEngine(json.RawMessage(`{"cardId":"card-adopted","verdict":"ask","note":"要保留旧入口吗？"}`)); err != nil {
		t.Fatal(err)
	}
	if err := h.AdoptedCardAnswer("card-adopted", "h-1", "做完了"); err != nil {
		t.Fatal(err)
	}
	h.mu.Lock()
	at := h.st.AdoptedTickets["tk1"]
	backlog := append([]Trigger(nil), h.st.Backlog...)
	h.mu.Unlock()
	if at.UserAnswered || !at.Asked {
		t.Fatalf("a host word answered the person's ask: asked=%v answered=%v", at.Asked, at.UserAnswered)
	}
	// The acceptance request (T11) is queued too; the host's word follows it.
	word := backlog[len(backlog)-1]
	if len(backlog) != 2 || word.ID != "card-card-adopted-a-h-1" || word.Human || word.Meta["cardResult"] != true || strings.Contains(word.Text, "主人的回答") {
		t.Fatalf("adopted host word %+v", backlog)
	}
	// The person's answer after it still counts as the answer.
	if err := h.AdoptedCardAnswer("card-adopted", "u-1", "保留"); err != nil {
		t.Fatal(err)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.st.AdoptedTickets["tk1"].UserAnswered || len(h.st.Backlog) != 3 || !h.st.Backlog[2].Human {
		t.Fatalf("the person's answer after a host word: answered=%v backlog=%+v", h.st.AdoptedTickets["tk1"].UserAnswered, h.st.Backlog)
	}
}

// card.create passes for and blocks through as they came, and returns the
// host's result whole (the card, and reused).
func TestCardCreatePassesForAndBlocks(t *testing.T) {
	var got CardDraft
	var answer json.RawMessage
	h := cardHost(t, "")
	h.cfg.CreateCard = func(_ context.Context, d CardDraft) (json.RawMessage, error) {
		got = d
		return answer, nil
	}
	answer = json.RawMessage(`{"card":{"id":"c2","state":"queued"},"reused":true}`)
	raw := json.RawMessage(`{"title":"做图表","assignee":"bot1","for":"c1","blocks":true,"doneWhen":"x","doneMeans":"三张图"}`)
	out, err := h.createCard(context.Background(), raw)
	if err != nil {
		t.Fatal(err)
	}
	if got.For != "c1" || !got.Blocks || got.DoneMeans != "三张图" || got.Parent != "" || got.Workspace != "" {
		t.Fatalf("draft %+v", got)
	}
	// The engine gets the host's result whole: the card and reused, not wrapped again.
	b, _ := json.Marshal(out)
	if string(b) != `{"card":{"id":"c2","state":"queued"},"reused":true}` {
		t.Fatalf("result %s", b)
	}
	// An answer with the card only is as before.
	answer = json.RawMessage(`{"card":{"id":"c3","state":"queued"}}`)
	if out, err = h.createCard(context.Background(), raw); err != nil {
		t.Fatal(err)
	}
	b, _ = json.Marshal(out)
	if string(b) != `{"card":{"id":"c3","state":"queued"}}` {
		t.Fatalf("result without reused %s", b)
	}
}

// roomsLocked and SetRooms: nothing is sent for a host without rooms, and
// a change queues rooms.changed for the engine (which hello then carries).
func TestSetRoomsQueuesRoomsChangedOnlyWhenChanged(t *testing.T) {
	h := cardHost(t, "")
	if h.roomsLocked() != nil {
		t.Fatal("a host without rooms has rooms")
	}
	h.SetRooms()
	h.mu.Lock()
	pending := h.st.RoomsPending
	h.mu.Unlock()
	if pending != nil {
		t.Fatalf("rooms queued without a list: %+v", pending)
	}
	rooms := func(n string) []Room {
		return []Room{{RoomID: "r1", Name: n, Members: []string{"me", "x"}, Peers: []string{"x"}}}
	}
	h.cfg.Rooms = func() []Room { return rooms("发布组") }
	h.SetRooms()
	// Not attached: the next hello carries them; nothing waits in the queue.
	h.mu.Lock()
	pending, sent := h.st.RoomsPending, h.roomsSent
	h.mu.Unlock()
	if pending != nil || len(sent) != 1 || sent[0].Name != "发布组" {
		t.Fatalf("pending %+v sent %+v", pending, sent)
	}
	// roomsKey tells two lists apart by what the engine reads.
	if roomsKey(rooms("a")) == roomsKey(rooms("b")) || roomsKey(nil) != roomsKey(nil) {
		t.Fatal("roomsKey does not identify a list")
	}
	// An empty list is a list: attached, it is queued like any other (the
	// engine then knows the bot left every group).
	h.cfg.Rooms = func() []Room { return nil }
	h.roomsSent = rooms("发布组")
	h.engine = &session{}
	h.SetRooms()
	h.mu.Lock()
	queued, key := h.st.RoomsPending, roomsKey(*h.st.RoomsPending)
	h.mu.Unlock()
	h.engine = nil
	if queued == nil || key != "[]" {
		t.Fatalf("an empty list was not queued as []: %+v %s", queued, key)
	}
}

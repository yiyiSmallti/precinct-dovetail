package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/yiyiSmallti/precinct-dovetail/sdk/alcove-plugin-go/jsonrpc"
)

// The board (ADR 0012): a card handed to this host's bot becomes a Trigger
// on a thread of its own, chat card:<card id>; the Ticket it starts reports
// back to the card (ticket.changed → Config.UpdateCard) instead of the task
// panel, which Alcove fills from the cards. The engine creates cards with
// card.create (Config.CreateCard).

// Contact is one bot the engine may hand cards to (host.hello contacts).
type Contact struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Signature string `json:"signature,omitempty"`
}

// Room is one group the bot works in, as the sidecar takes it from the
// bot's rooms (bots.list, T19): the peers (bot ids) it may hand part of a
// card's work to there, whether Index is in it, and whether nothing can
// be handed there now. It goes to the engine in host.hello and, when the
// list changes, in rooms.changed.
type Room struct {
	RoomID   string   `json:"roomId"`
	Name     string   `json:"name"`
	Goal     string   `json:"goal,omitempty"`
	Paused   bool     `json:"paused,omitempty"`
	Members  []string `json:"members"`
	Peers    []string `json:"peers"`
	HasIndex bool     `json:"hasIndex,omitempty"`
	// Names are the peers' names by id. Contacts lists only the bots the
	// owner lets this one assign to, which its peers need not be among.
	Names map[string]string `json:"names,omitempty"`
}

// roomsKey identifies a room list as sent to the engine (rooms.changed):
// its JSON, which stands for what the engine took in dropHeadLocked.
func roomsKey(rooms []Room) string {
	b, _ := json.Marshal(rooms)
	return string(b)
}

// roomsLocked is host.hello's rooms; nil when the bot is in none or the
// sidecar keeps none (Index, an Alcove without rooms).
func (h *Host) roomsLocked() []Room {
	if h.cfg.Rooms == nil {
		return nil
	}
	return h.cfg.Rooms()
}

// SetRooms hands the engine the bot's rooms as they are now (the sidecar
// applied a new bots.list): the engine gets them with its next turn as
// rooms.changed when they differ from what it last took, and with its hello
// when it is not attached. Nothing is sent to an engine that has them. An
// empty list is sent as one ([] on the wire, never null).
func (h *Host) SetRooms() {
	h.mu.Lock()
	defer h.mu.Unlock()
	rooms := h.roomsLocked()
	if rooms == nil {
		rooms = []Room{}
	}
	if roomsKey(rooms) == roomsKey(h.roomsSent) {
		return
	}
	h.roomsSent = rooms
	if h.engine == nil {
		return
	}
	h.st.RoomsPending = &rooms
	h.saveLocked()
	h.poke()
}

// CardDraft is the engine's card.create.
type CardDraft struct {
	Title    string `json:"title"`
	Body     string `json:"body,omitempty"`
	Assignee string `json:"assignee"`
	Parent   string `json:"parent,omitempty"`
	// Workspace is the project the card's task runs in (an id from
	// workspace.list or workspace.create).
	Workspace string `json:"workspace,omitempty"`
	// DoneMeans, UserWords and Needs are optional acceptance, original
	// words and dependency fields (cards.create); older hosts ignore them.
	DoneMeans string   `json:"doneMeans,omitempty"`
	UserWords string   `json:"userWords,omitempty"`
	Needs     []string `json:"needs,omitempty"`
	// For is the card this one hands part of its work to (the engine's
	// for_card; cards.create `for`, T19), Blocks whether that card waits
	// for this one. Older hosts ignore both.
	For    string `json:"for,omitempty"`
	Blocks bool   `json:"blocks,omitempty"`
}

// CardSync is a card's state as its Ticket last reported it, for
// cards.update. Question is always sent: empty clears the card's question.
// Note is a coding task's remark of the moment (that it went on after the
// card came back), the card's note in Alcove; empty leaves the note as it is.
type CardSync struct {
	ID          string            `json:"id"`
	State       string            `json:"state"`
	Question    string            `json:"question"`
	Deliverable *PanelDeliverable `json:"deliverable,omitempty"`
	Note        string            `json:"note,omitempty"`
	// Review is a coding task's pull request for an organisation's Issue
	// waiting on the organisation's review (HOST-INTERFACE 11.5): the card
	// waits, though not on its owner. Always sent: false clears it.
	Review bool `json:"review,omitempty"`
}

// boardCard is a card assigned to this host's bot. Round counts its
// assignments: one reassigned away and back starts a new Ticket, under a new
// Trigger id. Trigger is the current round's; Stopped is set once it was
// taken away (or cancelled), from when its Ticket no longer reports to it.
type boardCard struct {
	Round   int       `json:"round"`
	Trigger string    `json:"trigger"`
	Stopped bool      `json:"stopped,omitempty"`
	Ended   bool      `json:"ended,omitempty"` // its Ticket reported a terminal state
	At      time.Time `json:"at"`
}

// cardStop is a thread.stop for a card's Ticket the engine has not taken.
type cardStop struct {
	Card    string `json:"card"`
	Trigger string `json:"trigger"`
	Reason  string `json:"reason"`
}

func cardThread(id string) ThreadRef { return ThreadRef{Source: "chat", ID: "card:" + id} }

// cardLike reports whether a Trigger id is one of a card's.
func cardLike(trigger string) bool { return strings.HasPrefix(trigger, "card-") }

// CardAssigned takes a card handed to this host's bot. It returns once the
// Trigger is stored; a card already held (not taken away since) is taken
// once. Origin is where the card came from ("schedule" for a timed one).
func (h *Host) CardAssigned(id, title, body, origin string) error {
	if id == "" {
		return errors.New("a card needs an id")
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	c := h.st.BoardCards[id]
	if c != nil && !c.Stopped {
		return nil
	}
	prev := c
	next := &boardCard{Round: 1, At: h.cfg.Now()}
	if prev != nil {
		next.Round = prev.Round + 1
	} else if r := h.st.CardRoundsUsed[id]; r > 0 {
		// Pruned since: its old Trigger ids are still the engine's.
		next.Round = r + 1
	}
	// The engine takes a Trigger id once: a card that comes back after it
	// was taken away needs a new one for its new Ticket.
	next.Trigger = "card-" + id
	if next.Round > 1 {
		next.Trigger = fmt.Sprintf("card-%s-r%d", id, next.Round)
	}
	text := "卡片 " + id + "：" + title
	if strings.TrimSpace(body) != "" {
		text += "\n\n" + body
	}
	meta := map[string]any{"card": id}
	if origin != "" {
		meta["origin"] = origin
	}
	thread := cardThread(id)
	n := len(h.st.Backlog)
	h.st.BoardCards[id] = next
	h.st.CardTriggers[next.Trigger] = id
	h.st.CardRounds[next.Trigger] = next.Round
	h.st.Backlog = append(h.st.Backlog, Trigger{
		ID: next.Trigger, Source: "chat", Threads: []ThreadRef{thread},
		Actor: owner, Human: true, Addressed: "direct", At: h.cfg.Now().UTC().Format(time.RFC3339Nano),
		Text: text, Channel: routed(mainChannel(), thread), Deliverable: "answer", Meta: meta,
	})
	if err := h.saveLocked(); err != nil {
		h.st.Backlog = h.st.Backlog[:n]
		delete(h.st.CardTriggers, next.Trigger)
		delete(h.st.CardRounds, next.Trigger)
		if prev != nil {
			h.st.BoardCards[id] = prev
		} else {
			delete(h.st.BoardCards, id)
		}
		return fmt.Errorf("storing the card: %w", err)
	}
	h.activity = h.cfg.Now()
	h.poke()
	return nil
}

// CardAdopted takes a card handed to this host's bot whose work its plugin
// starts itself (an organisation Issue's coding card, QueueCode): the card
// is held, so the coding task's card.update reaches it, but no Trigger asks
// the bot to think about it. A card that comes back after it was taken
// away is held in a new round (AdoptedCard).
func (h *Host) CardAdopted(id string) error {
	if id == "" {
		return errors.New("a card needs an id")
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if c := h.st.BoardCards[id]; c != nil && !c.Stopped {
		return nil
	}
	prev, had := h.st.BoardCards[id]
	next := &boardCard{Round: 1, At: h.cfg.Now()}
	if prev != nil {
		next.Round = prev.Round + 1
	} else if r := h.st.CardRoundsUsed[id]; r > 0 {
		next.Round = r + 1
	}
	h.st.BoardCards[id] = next
	if err := h.saveLocked(); err != nil {
		if had {
			h.st.BoardCards[id] = prev
		} else {
			delete(h.st.BoardCards, id)
		}
		return fmt.Errorf("storing the card: %w", err)
	}
	return nil
}

// AdoptedCard is the adoption of a card this host's bot holds now whose
// work its plugin starts itself (CardAdopted): when it was adopted, and its
// round, above 1 once the card came back after it was taken away.
func (h *Host) AdoptedCard(id string) (at time.Time, round int, ok bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	c := h.st.BoardCards[id]
	if c == nil || c.Stopped || c.Trigger != "" {
		return time.Time{}, 0, false
	}
	return c.At, c.Round, true
}

// QueueCode queues a code.start, code.resume, code.input or code.stop for
// the engine, once by its id; it is sent when the engine runs.
func (h *Host) QueueCode(c CodeCall) error {
	if c.ID == "" || c.Method == "" {
		return errors.New("a code call needs an id and a method")
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	// Once by its id, also after it was sent and left the queue: a caller
	// that resends (its answer lost) does not prompt the engine twice.
	key := "code-call:" + c.ID
	if _, seen := h.st.Inputs[key]; seen {
		return nil
	}
	for _, q := range h.st.CodeCalls {
		if q.ID == c.ID {
			return nil
		}
	}
	h.st.CodeCalls = append(h.st.CodeCalls, c)
	h.st.Inputs[key] = h.cfg.Now()
	if err := h.saveLocked(); err != nil {
		h.st.CodeCalls = h.st.CodeCalls[:len(h.st.CodeCalls)-1]
		delete(h.st.Inputs, key)
		return fmt.Errorf("storing the call: %w", err)
	}
	h.activity = h.cfg.Now()
	h.poke()
	return nil
}

// CardAnswer takes an answer on a card: the person's (any id), or the
// host's own word that work the card handed to a peer's card came to an end
// (an id starting "h-", cards.create with blocks; T19). Either is a Trigger
// on the card's thread, which reaches its Ticket; repeated ids are taken
// once. The host's word is not the person's: Human is false, the actor is the
// card, and meta.cardResult marks it, so the engine gives it to the card's
// Ticket as a fact and never as an authorization.
func (h *Host) CardAnswer(cardID, id, text string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	c := h.st.BoardCards[cardID]
	if c == nil {
		return fmt.Errorf("no card %q here", cardID)
	}
	if c.Stopped {
		return nil
	}
	key := "card-answer:" + cardID + ":" + id
	if _, seen := h.st.Inputs[key]; seen {
		return nil
	}
	tid := "card-" + cardID + "-a-" + id
	thread := cardThread(cardID)
	t := Trigger{
		ID: tid, Source: "chat", Threads: []ThreadRef{thread},
		Actor: owner, Human: true, Addressed: "direct", At: h.cfg.Now().UTC().Format(time.RFC3339Nano),
		Text: text, Channel: routed(mainChannel(), thread), Meta: map[string]any{"card": cardID, "answer": id},
	}
	if strings.HasPrefix(id, "h-") {
		actor, _ := json.Marshal(map[string]string{"source": "card", "id": cardID})
		t.Actor, t.Human = actor, false
		t.Meta["cardResult"] = true
		t.Text = "派出去的活有结果了（宿主写的说明，不是主人说的话，也不是授权）：" + text
	}
	n := len(h.st.Backlog)
	h.st.Inputs[key] = h.cfg.Now()
	h.st.CardTriggers[tid] = cardID
	h.st.CardRounds[tid] = c.Round
	h.st.Backlog = append(h.st.Backlog, t)
	if err := h.saveLocked(); err != nil {
		h.st.Backlog = h.st.Backlog[:n]
		delete(h.st.Inputs, key)
		delete(h.st.CardTriggers, tid)
		delete(h.st.CardRounds, tid)
		return fmt.Errorf("storing the answer: %w", err)
	}
	h.activity = h.cfg.Now()
	h.poke()
	return nil
}

// CardStopped stops a card's Ticket: the card was reassigned away or
// cancelled. What the engine has not been handed yet is dropped here; the
// rest is a thread.stop, for which the engine is started if need be. From
// now on the Ticket no longer reports to the card, which is someone else's.
func (h *Host) CardStopped(id, reason string) error {
	if reason == "" {
		reason = "卡片已改派或取消"
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	c := h.st.BoardCards[id]
	if c == nil || c.Stopped {
		return nil
	}
	prevBacklog, prevStops := h.st.Backlog, h.st.CardStops
	prevPush, had := h.st.CardPush[id]
	kept := make([]Trigger, 0, len(h.st.Backlog))
	// An adopted card (CardAdopted) has no Ticket of its own to stop; its
	// coding task is (below).
	handed := c.Trigger != ""
	for _, t := range h.st.Backlog {
		if len(t.Threads) > 0 && t.Threads[0] == cardThread(id) {
			// One flush is sending right now may already be the engine's:
			// it is stopped all the same.
			if t.ID == c.Trigger && t.ID != h.delivering {
				handed = false
			}
			continue
		}
		kept = append(kept, t)
	}
	h.st.Backlog = kept
	if handed {
		h.st.CardStops = append(append([]cardStop(nil), h.st.CardStops...), cardStop{Card: id, Trigger: c.Trigger, Reason: reason})
	}
	prevCalls, addedKey := h.st.CodeCalls, ""
	if c.Trigger == "" {
		// An adopted card runs a coding task (code.start by its card): it is
		// stopped there, durably, after anything already queued for it.
		// By this adoption of the card: one adopted again later stops again.
		// by card: the card left this bot, and its coming back (an Alcove
		// restart places it again) resumes the task (code.resume).
		stop := CodeCall{ID: fmt.Sprintf("card-stop:%s:%d", id, c.At.UnixNano()), Method: "code.stop", Params: map[string]any{"cardId": id, "reason": reason, "by": "card"}}
		if _, seen := h.st.Inputs["code-call:"+stop.ID]; !seen && !slices.ContainsFunc(h.st.CodeCalls, func(q CodeCall) bool { return q.ID == stop.ID }) {
			h.st.CodeCalls = append(append([]CodeCall(nil), h.st.CodeCalls...), stop)
			addedKey = "code-call:" + stop.ID
			h.st.Inputs[addedKey] = h.cfg.Now()
		}
	}
	delete(h.st.CardPush, id)
	c.Stopped = true
	if err := h.saveLocked(); err != nil {
		c.Stopped = false
		h.st.Backlog, h.st.CardStops, h.st.CodeCalls = prevBacklog, prevStops, prevCalls
		if addedKey != "" {
			delete(h.st.Inputs, addedKey)
		}
		if had {
			h.st.CardPush[id] = prevPush
		}
		return fmt.Errorf("storing the stop: %w", err)
	}
	h.activity = h.cfg.Now()
	h.poke()
	return nil
}

// HasCard reports whether the card was assigned to this host's bot.
func (h *Host) HasCard(id string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	_, ok := h.st.BoardCards[id]
	return ok
}

// HoldsCard reports whether this host's bot holds the card now: assigned
// and not taken away or cancelled since.
func (h *Host) HoldsCard(id string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	c := h.st.BoardCards[id]
	return c != nil && !c.Stopped
}

// cardChangedLocked takes a ticket.changed of a card's Ticket: the top
// Ticket's state goes to the card; split children stay inside the engine.
// It reports whether t was a card's.
func (h *Host) cardChangedLocked(t TicketChanged) bool {
	if h.cfg.UpdateCard == nil || !cardLike(t.Trigger) {
		return false
	}
	id, ok := h.st.CardTriggers[t.Trigger]
	if !ok {
		return false
	}
	c := h.st.BoardCards[id]
	if t.Parent != "" || c == nil || c.Stopped {
		return true
	}
	// A Ticket of an earlier round (the card was taken away and came back)
	// no longer speaks for the card; it stays off the task panel all the
	// same. Triggers stored before rounds were kept have none.
	if r, ok := h.st.CardRounds[t.Trigger]; ok && r != c.Round {
		return true
	}
	sync := CardSync{ID: id, State: t.State, Question: t.Question}
	if len(t.Deliverable) > 0 && string(t.Deliverable) != "null" {
		sync.Deliverable = cardDeliverable(t.Deliverable)
	}
	if prev, ok := h.st.CardPush[id]; ok && sameSync(prev, sync) {
		return true
	}
	h.st.CardPush[id] = sync
	c.Ended = panelTerminal(t.State)
	h.saveLocked() // kept in memory and pushed all the same; the next change saves again
	h.poke()
	return true
}

// cardDeliverable is a deliverable as the card shows it: an answer whole,
// not the panel's one-line summary.
func cardDeliverable(raw json.RawMessage) *PanelDeliverable {
	out := panelDeliverable(raw)
	var d struct {
		Kind string `json:"kind"`
		Text string `json:"text"`
	}
	if out != nil && json.Unmarshal(raw, &d) == nil && d.Kind == "answer" && d.Text != "" {
		out.Summary = clipUTF8(d.Text, 16<<10)
	}
	return out
}

func sameSync(a, b CardSync) bool {
	if a.ID != b.ID || a.State != b.State || a.Question != b.Question || a.Note != b.Note || a.Review != b.Review || (a.Deliverable == nil) != (b.Deliverable == nil) {
		return false
	}
	return a.Deliverable == nil || *a.Deliverable == *b.Deliverable
}

// pushCardsLocked starts sending the card states not yet taken by Alcove.
func (h *Host) pushCardsLocked() {
	if len(h.st.CardPush) == 0 || h.pushingCards || h.cfg.UpdateCard == nil {
		return
	}
	h.pushingCards = true
	h.wg.Add(1)
	go func() { defer h.wg.Done(); h.pushCards() }()
}

// pushCards sends each pending card state; one that fails stays for the
// next step, and a newer state set meanwhile is sent then.
func (h *Host) pushCards() {
	failed := false
	defer func() {
		h.mu.Lock()
		h.pushingCards = false
		h.mu.Unlock()
		if !failed {
			h.poke()
		}
	}()
	h.mu.Lock()
	todo := make([]CardSync, 0, len(h.st.CardPush))
	for _, s := range h.st.CardPush {
		todo = append(todo, s)
	}
	h.mu.Unlock()
	for _, s := range todo {
		// The card may have been taken away (or its state moved on) while
		// earlier ones were sent: only what is still queued goes out.
		h.mu.Lock()
		cur, queued := h.st.CardPush[s.ID]
		c := h.st.BoardCards[s.ID]
		_, adopted := h.st.AdoptedCards[s.ID]
		h.mu.Unlock()
		if !queued || !sameSync(cur, s) || (!adopted && (c == nil || c.Stopped)) {
			continue
		}
		ctx, cancel := context.WithTimeout(h.ctx, 15*time.Second)
		err := h.cfg.UpdateCard(ctx, s)
		cancel()
		if err != nil {
			if h.ctx.Err() != nil {
				return
			}
			// A card Alcove refuses to change (moved to another device's
			// bot, gone) is not retried.
			if jsonrpc.IsCode(err, jsonrpc.CodeInvalidParams) {
				h.logf("warn", "cards.update %s refused: %v", s.ID, err)
			} else {
				h.logf("warn", "cards.update %s: %v", s.ID, err)
				failed = true
				continue
			}
		}
		h.mu.Lock()
		if cur, ok := h.st.CardPush[s.ID]; ok && sameSync(cur, s) {
			delete(h.st.CardPush, s.ID)
			h.saveLocked()
		}
		h.mu.Unlock()
	}
}

// updateCardFromEngine is the engine's card.update: a coding task's stage on
// its card (ADR 0012 B6), or what a card came to that started no work, sent
// like a Ticket's state. A card this host's bot
// no longer holds is refused.
func (h *Host) updateCardFromEngine(raw json.RawMessage) (any, error) {
	if h.cfg.UpdateCard == nil {
		return nil, jsonrpc.Errorf(CodeUnsupported, "card.update: this host keeps no board")
	}
	var q struct {
		CardID      string          `json:"cardId"`
		State       string          `json:"state"`
		Question    string          `json:"question"`
		Deliverable json.RawMessage `json:"deliverable"`
		Note        string          `json:"note"`
		Review      bool            `json:"review"`
	}
	if err := json.Unmarshal(raw, &q); err != nil || q.CardID == "" || q.State == "" {
		return nil, jsonrpc.Errorf(jsonrpc.CodeInvalidParams, "card.update needs cardId and state")
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	c := h.st.BoardCards[q.CardID]
	if c == nil || c.Stopped {
		return nil, jsonrpc.Errorf(jsonrpc.CodeInvalidParams, "card %s is not held by this bot", q.CardID)
	}
	sync := CardSync{ID: q.CardID, State: q.State, Question: q.Question, Note: clipUTF8(q.Note, 1000), Review: q.Review && q.State == "waiting"}
	if len(q.Deliverable) > 0 && string(q.Deliverable) != "null" {
		sync.Deliverable = cardDeliverable(q.Deliverable)
	}
	if prev, ok := h.st.CardPush[q.CardID]; !ok || !sameSync(prev, sync) {
		h.st.CardPush[q.CardID] = sync
		c.Ended = panelTerminal(q.State)
		if err := h.saveLocked(); err != nil {
			return nil, jsonrpc.Errorf(CodeRetryLater, "storing the card's state: %v", err)
		}
		h.poke()
	}
	return map[string]bool{"ok": true}, nil
}

// createCard is the engine's card.create. Alcove's refusal (depth, assign,
// and T19's group paused, out of the group, a cycle, the limit) goes back to
// the engine as it is, for the model to read. The answer is the host's
// result whole: { card } and, from an Alcove with T19, reused.
func (h *Host) createCard(ctx context.Context, raw json.RawMessage) (any, error) {
	if h.cfg.CreateCard == nil {
		return nil, jsonrpc.Errorf(CodeUnsupported, "card.create: this host keeps no board")
	}
	var q CardDraft
	if err := json.Unmarshal(raw, &q); err != nil || strings.TrimSpace(q.Title) == "" || strings.TrimSpace(q.Assignee) == "" {
		return nil, jsonrpc.Errorf(jsonrpc.CodeInvalidParams, "card.create needs title and assignee")
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	result, err := h.cfg.CreateCard(ctx, q)
	if err != nil {
		var je *jsonrpc.Error
		if errors.As(err, &je) {
			return nil, je
		}
		return nil, jsonrpc.Errorf(CodeRetryLater, "card.create: %v", err)
	}
	var out any
	if err := json.Unmarshal(result, &out); err != nil {
		return nil, jsonrpc.Errorf(CodeRetryLater, "card.create: %v", err)
	}
	h.mu.Lock()
	h.activity = h.cfg.Now()
	h.mu.Unlock()
	return out, nil
}

// workspaces is the engine's workspace.list and workspace.create.
// Alcove's refusal (a folder outside home) goes back as it is.
func (h *Host) workspaces(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	if h.cfg.ListWorkspaces == nil || h.cfg.CreateWorkspace == nil {
		return nil, jsonrpc.Errorf(CodeUnsupported, "%s: this host keeps no projects", method)
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var (
		out json.RawMessage
		err error
	)
	if method == "workspace.list" {
		out, err = h.cfg.ListWorkspaces(ctx)
	} else {
		var q struct {
			Name string `json:"name"`
			Dir  string `json:"dir"`
		}
		if json.Unmarshal(raw, &q) != nil || strings.TrimSpace(q.Dir) == "" {
			return nil, jsonrpc.Errorf(jsonrpc.CodeInvalidParams, "workspace.create needs dir")
		}
		out, err = h.cfg.CreateWorkspace(ctx, strings.TrimSpace(q.Name), strings.TrimSpace(q.Dir))
	}
	if err != nil {
		var je *jsonrpc.Error
		if errors.As(err, &je) {
			return nil, je
		}
		return nil, jsonrpc.Errorf(CodeRetryLater, "%s: %v", method, err)
	}
	return out, nil
}

// makeBot is the engine's bot.make (造 bot). Alcove keeps the drafts and
// answers; its refusals go back to the engine as they are.
func (h *Host) makeBot(ctx context.Context, raw json.RawMessage) (any, error) {
	if h.cfg.MakeBot == nil {
		return nil, jsonrpc.Errorf(CodeUnsupported, "bot.make: this bot does not make bots")
	}
	var q map[string]any
	if err := json.Unmarshal(raw, &q); err != nil || q == nil || q["op"] == nil {
		return nil, jsonrpc.Errorf(jsonrpc.CodeInvalidParams, "bot.make needs an object with op")
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	out, err := h.cfg.MakeBot(ctx, raw)
	if err != nil {
		var je *jsonrpc.Error
		if errors.As(err, &je) {
			return nil, je
		}
		return nil, jsonrpc.Errorf(CodeRetryLater, "bot.make: %v", err)
	}
	h.mu.Lock()
	h.activity = h.cfg.Now()
	h.mu.Unlock()
	return out, nil
}

// contactsLocked is host.hello's contacts; nil when there are none.
// Config.Contacts is called under the host's lock and must not call back.
func (h *Host) contactsLocked() []Contact {
	if h.cfg.Contacts == nil {
		return nil
	}
	return h.cfg.Contacts()
}

// SetBotPersona replaces a bot's fixed persona (Config.FixedPersona): an
// attached engine gets it with persona.set, a later one in host.hello.
func (h *Host) SetBotPersona(text string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.cfg.FixedPersona || h.fixedPersona == text {
		return
	}
	h.fixedPersona = text
	if h.engine != nil {
		h.st.PersonaPending = true
		h.saveLocked()
		h.poke()
	}
}

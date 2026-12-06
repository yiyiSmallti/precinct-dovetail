package core

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"time"

	"github.com/yiyiSmallti/precinct-dovetail/plugins/alcove/cloister/internal/cloister"
)

// Turn is a bot turn Cloister gave this device (bot.turn): its triggers go
// to the daily sidecar over the org link; the engine's messages go back to
// Cloister as they come (POST /v1/bot/outbox without turn_id, so the user
// sees them at once), and once daily reports the turn done, or TurnTimeout
// after the last delivery, the turn is closed with every message it
// produced (POST /v1/bot/outbox with turn_id; message ids make the repeat
// harmless).
type Turn struct {
	ID        string                   `json:"id"`
	Triggers  []json.RawMessage        `json:"triggers"`
	Command   *cloister.ProjectCommand `json:"project_command,omitempty"`
	Delivered int                      `json:"delivered"`
	Messages  []json.RawMessage        `json:"messages,omitempty"`
	Since     time.Time                `json:"since"`
	Done      bool                     `json:"done,omitempty"` // daily reported it; closing is pending
	closing   bool                     // one HTTP close at a time
	// delivering is set while pump hands daily the next trigger; doneEarly
	// records a done daily reported for that trigger before pump counted it.
	delivering, doneEarly bool
}

const keepClosed = 64

func (c *Core) storeTurn(t *Turn, eventID string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	previousEvent := c.st.LastEventID
	if eventID != "" {
		c.st.LastEventID = eventID
	}
	_, exists := c.st.Turns[t.ID]
	add := !exists && !contains(c.st.Closed, t.ID)
	if add {
		if c.st.Turns == nil {
			c.st.Turns = map[string]*Turn{}
		}
		t.Since = time.Now().UTC()
		c.st.Turns[t.ID] = t
	}
	err := c.save()
	if err != nil {
		c.st.LastEventID = previousEvent
		if add {
			delete(c.st.Turns, t.ID)
		}
	}
	return err
}

func (t *Turn) size() int {
	if t.Command != nil {
		return 1
	}
	return len(t.Triggers)
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// openTurns returns the open turns, oldest first; the caller holds mu.
func (c *Core) openTurns() []*Turn {
	out := make([]*Turn, 0, len(c.st.Turns))
	for _, t := range c.st.Turns {
		out = append(out, t)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Since.Before(out[j].Since) })
	return out
}

// pump delivers every trigger not yet delivered, in turn order. It stops at
// the first failure (no daily sidecar yet); the org link's Connected and the
// next event call it again.
func (c *Core) pump() {
	c.pumpMu.Lock()
	defer c.pumpMu.Unlock()
	for {
		c.mu.Lock()
		var turn *Turn
		var trig json.RawMessage
		for _, t := range c.openTurns() {
			if t.Delivered < t.size() {
				turn = t
				if t.Command == nil {
					trig = t.Triggers[t.Delivered]
				}
				break
			}
		}
		var id string
		var delivered int
		if turn != nil {
			id, delivered = turn.ID, turn.Delivered
		}
		c.mu.Unlock()
		if turn == nil {
			return
		}
		// A turn given while this device was offline may have been cancelled
		// since: the bot was switched away and Cloister requeued its triggers
		// for the new instance. The event stream replays the turn before that
		// switch, so the instance list is asked again before the turn's first
		// trigger reaches the engine here.
		if delivered == 0 {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			err := c.syncInstances(ctx)
			cancel()
			if err != nil {
				c.logf("warn", "turn %s: bot instances: %v", id, err)
				return
			}
			if !c.botActive() {
				c.logf("info", "turn %s dropped: the bot runs elsewhere now", id)
				c.forgetTurn(id)
				continue
			}
		}
		if turn.Command != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			err := c.link.DeliverProjectCommand(ctx, turn.Command)
			cancel()
			if err != nil {
				if c.link.IsConnected() {
					c.logf("warn", "turn %s: org.project.command: %v", id, err)
				}
				return
			}
		} else {
			rt, err := rewriteTrigger(trig, id)
			if err != nil {
				c.logf("error", "turn %s: dropping a trigger: %v", id, err)
			} else {
				c.mu.Lock()
				turn.delivering = true
				c.mu.Unlock()
				ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				_, err = c.link.Deliver(ctx, rt, id)
				cancel()
				c.mu.Lock()
				turn.delivering = false
				if err != nil {
					turn.doneEarly = false
				}
				c.mu.Unlock()
				if err != nil {
					if c.link.IsConnected() {
						c.logf("warn", "turn %s: org.deliver: %v", id, err)
					}
					return
				}
			}
		}
		c.mu.Lock()
		closeNow := false
		if t := c.st.Turns[id]; t == turn && t.Delivered == delivered {
			t.Delivered++
			t.Since = time.Now().UTC() // the timeout counts from the last delivery
			if t.doneEarly && t.Delivered == t.size() {
				t.Done, closeNow = true, true
			}
			t.doneEarly = false
			c.save()
		}
		c.mu.Unlock()
		if closeNow {
			c.spawn(func() { c.closeTurn(id) })
		}
	}
}

// rewriteTrigger turns a Cloister trigger into one the daily engine takes
// over the org link: source "org" (wecom stays wecom), the original source
// in meta.cloisterSource, and the turn id in meta.turnId and in the
// channel address, from which the engine's reply carries it back.
//
// Each thread is named by its own source the way Cloister's bot host names
// it for the engine in the cloud (bothost daily.ts, toEngine): wecom and
// schedule threads keep theirs, every other is "org". The bot's workspace is
// replicated between the cloud and this device, so a ticket subscribed to a
// thread on one side must find the same thread key here. A WeCom message is
// also on the member's main conversation (client:main), which is org:main
// for a client message and so must be for a WeCom one too.
func rewriteTrigger(raw json.RawMessage, turnID string) (json.RawMessage, error) {
	var t map[string]any
	if err := json.Unmarshal(raw, &t); err != nil {
		return nil, err
	}
	src, _ := t["source"].(string)
	if src == "" {
		return nil, errors.New("trigger without source")
	}
	to := "org"
	if src == "wecom" {
		to = "wecom"
	}
	t["source"] = to
	thread := "main"
	if ths, ok := t["threads"].([]any); ok {
		for i, x := range ths {
			if th, ok := x.(map[string]any); ok {
				if i == 0 {
					if id, _ := th["id"].(string); id != "" {
						thread = id
					}
				}
				if ts, _ := th["source"].(string); ts != "wecom" && ts != "schedule" {
					th["source"] = "org"
				}
			}
		}
	}
	meta, _ := t["meta"].(map[string]any)
	if meta == nil {
		meta = map[string]any{}
	}
	meta["cloisterSource"], meta["turnId"] = src, turnID
	t["meta"] = meta
	ch, _ := t["channel"].(map[string]any)
	if ch == nil {
		ch = map[string]any{"source": src, "thread": thread}
	}
	addr, _ := ch["address"].(map[string]any)
	if addr == nil {
		addr = map[string]any{}
	}
	if orig, _ := ch["source"].(string); orig != "" {
		addr["cloisterSource"] = orig
	} else {
		addr["cloisterSource"] = src
	}
	addr["turnId"] = turnID
	ch["address"], ch["source"] = addr, to
	if _, ok := ch["thread"].(string); !ok {
		ch["thread"] = thread
	}
	t["channel"] = ch
	return json.Marshal(t)
}

// restoreMessage undoes rewriteTrigger on an engine message: the channel
// gets its Cloister source back and loses the org link's address keys. It
// returns the turn id the address carried.
func restoreMessage(raw json.RawMessage) (json.RawMessage, string, error) {
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, "", err
	}
	id, _ := m["id"].(string)
	if id == "" {
		return nil, "", errors.New("message without id")
	}
	ch, _ := m["channel"].(map[string]any)
	turn := ""
	if ch != nil {
		if addr, _ := ch["address"].(map[string]any); addr != nil {
			turn, _ = addr["turnId"].(string)
			if orig, _ := addr["cloisterSource"].(string); orig != "" {
				ch["source"] = orig
			}
			delete(addr, "turnId")
			delete(addr, "cloisterSource")
		}
	}
	b, err := json.Marshal(m)
	return b, turn, err
}

// linkHandler serves the daily sidecar's org.send, org.turn_done and org.action.
type linkHandler Core

func (h *linkHandler) Send(ctx context.Context, message json.RawMessage, turnID string) error {
	c := (*Core)(h)
	msg, addrTurn, err := restoreMessage(message)
	if err != nil {
		c.logf("warn", "org.send: dropping a malformed message: %v", err)
		return nil
	}
	if turnID == "" {
		turnID = addrTurn
	}
	err = c.call(ctx, func(tok string) error {
		_, err := c.client().Outbox(ctx, tok, "", []json.RawMessage{msg})
		return err
	})
	switch {
	case cloister.Status(err) == http.StatusForbidden, cloister.Status(err) == http.StatusBadRequest,
		errors.Is(err, errNotJoined), errors.Is(err, errWiped):
		// This device is no longer the active instance (the bot moved; the
		// turn was requeued to the new one), the message is not valid, or the
		// org is gone: nobody will take it.
		c.logf("warn", "org.send: message %s not taken: %v", msgID(msg), err)
		return nil
	case err != nil:
		return err
	}
	if turnID != "" {
		c.mu.Lock()
		if t := c.st.Turns[turnID]; t != nil {
			id := msgID(msg)
			dup := false
			for _, m := range t.Messages {
				dup = dup || msgID(m) == id
			}
			if !dup {
				t.Messages = append(t.Messages, msg)
				c.save()
			}
		}
		c.mu.Unlock()
	}
	return nil
}

func msgID(raw json.RawMessage) string {
	var m struct {
		ID string `json:"id"`
	}
	json.Unmarshal(raw, &m)
	return m.ID
}

// Action is a click on a card the daily assistant shows for cloister; only
// cards reach here, never the settings page.
func (h *linkHandler) Action(ctx context.Context, id, action string) error {
	if id == SettingsID || id == ProjectsID {
		return errors.New("org.action: " + id + " is not a card")
	}
	return (*Core)(h).UIAction(ctx, id, action, nil)
}

func (h *linkHandler) TurnDone(turnID string) error {
	c := (*Core)(h)
	c.mu.Lock()
	t := c.st.Turns[turnID]
	if t != nil && t.Command == nil && t.Delivered < len(t.Triggers) {
		// Daily is done with what it got, not with the turn: closing now
		// would end it in Cloister with the rest undelivered. Daily reports
		// it again once the rest arrived and was answered. Daily answers
		// org.deliver before it can report the trigger done, so a done for
		// the last trigger may arrive before pump has counted that delivery:
		// pump closes the turn once it has.
		delivered, size := t.Delivered, len(t.Triggers)
		if t.delivering && delivered+1 == size {
			t.doneEarly = true
		}
		c.mu.Unlock()
		c.logf("debug", "turn %s: done reported with %d of %d triggers delivered; kept open", turnID, delivered, size)
		return nil
	}
	if t != nil {
		delivered, done := t.Delivered, t.Done
		if t.Command != nil {
			t.Delivered = t.size()
		}
		t.Done = true
		if err := c.save(); err != nil {
			t.Delivered, t.Done = delivered, done
			c.mu.Unlock()
			return err
		}
	}
	c.mu.Unlock()
	if t != nil {
		c.spawn(func() { c.closeTurn(turnID) })
	}
	return nil
}

// closeTurn reports the turn's completion to Cloister. A turn cancelled by
// a switch is dropped; a network failure leaves it for the timer to retry.
func (c *Core) closeTurn(id string) {
	c.mu.Lock()
	t := c.st.Turns[id]
	if t == nil || t.closing || (t.Command != nil && !t.Done) {
		c.mu.Unlock()
		return
	}
	t.closing = true
	msgs := append([]json.RawMessage(nil), t.Messages...)
	command := t.Command
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		t.closing = false
		c.mu.Unlock()
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	err := c.call(ctx, func(tok string) error {
		if command != nil {
			return c.client().AckProjectCommand(ctx, tok, command)
		}
		_, err := c.client().Outbox(ctx, tok, id, msgs)
		return err
	})
	switch s := cloister.Status(err); {
	case err == nil:
	case s == http.StatusConflict || s == http.StatusForbidden || errors.Is(err, errWiped) || errors.Is(err, errNotJoined):
		c.logf("info", "turn %s dropped: %v", id, err)
	default:
		c.logf("warn", "closing turn %s: %v", id, err)
		return
	}
	c.forgetTurn(id)
}

// forgetTurn drops a closed turn, remembering its id so that a replayed
// bot.turn does not open it again.
func (c *Core) forgetTurn(id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.st.Turns, id)
	c.st.Closed = append(c.st.Closed, id)
	if len(c.st.Closed) > keepClosed {
		c.st.Closed = c.st.Closed[len(c.st.Closed)-keepClosed:]
	}
	c.save()
}

// turnTimer closes turns daily reported done but that failed to close, and
// turns delivered TurnTimeout ago that daily never reported.
func (c *Core) turnTimer(ctx context.Context) {
	tick := min(c.cfg.TurnTimeout/10, 30*time.Second)
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(tick):
		}
		c.mu.Lock()
		var due []string
		for _, t := range c.openTurns() {
			if t.Delivered == t.size() && (t.Done || (t.Command == nil && time.Since(t.Since) > c.cfg.TurnTimeout)) {
				due = append(due, t.ID)
			}
		}
		c.mu.Unlock()
		for _, id := range due {
			c.closeTurn(id)
		}
		// A delivery that failed on a healthy link (timeout, transient error)
		// is retried here; pump returns at once when nothing is pending.
		c.pump()
	}
}

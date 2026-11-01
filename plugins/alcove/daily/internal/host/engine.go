package host

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"strings"
	"time"

	"github.com/yiyiSmallti/precinct-dovetail/sdk/alcove-plugin-go/jsonrpc"
)

// session is one engine connection.
type session struct {
	h        *Host
	nc       net.Conn
	conn     *jsonrpc.Conn
	attached bool // hello succeeded
	closing  bool // engine.idle answered quiescent
	busy     bool // a flush is running
}

func (h *Host) accept() {
	for {
		nc, err := h.cfg.Listener.Accept()
		if err != nil {
			if h.ctx.Err() == nil && !errors.Is(err, net.ErrClosed) {
				h.logf("error", "daily-tools endpoint: %v", err)
			}
			return
		}
		s := &session{h: h, nc: nc}
		s.conn = jsonrpc.New(nc, nc, s)
		go func() {
			s.conn.Serve(h.ctx)
			nc.Close()
			h.detach(s)
		}()
	}
}

func (h *Host) detach(s *session) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.engine != s {
		return
	}
	h.engine = nil
	h.idleAsked = false
	if s.closing {
		h.logf("info", "daily turn process exited after idle")
	} else {
		// A crash loop must not spin: back off before the next launch.
		h.failures++
		back := min(time.Duration(1<<min(h.failures, 8))*time.Second, 5*time.Minute)
		h.notBefore = h.cfg.Now().Add(back)
		h.logf("warn", "daily turn process disconnected; next start in %s at the earliest", back)
	}
	h.poke()
}

func (s *session) Request(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	h := s.h
	if method == "host.hello" {
		return s.hello(raw)
	}
	h.mu.Lock()
	ok := s.attached
	h.mu.Unlock()
	if !ok {
		return nil, jsonrpc.Errorf(CodeNotReady, "host.hello first")
	}
	switch method {
	case "channel.send":
		var q struct {
			Message OutboxMessage `json:"message"`
		}
		if err := json.Unmarshal(raw, &q); err != nil || q.Message.ID == "" {
			return nil, jsonrpc.Errorf(jsonrpc.CodeInvalidParams, "channel.send needs a message")
		}
		return h.send(ctx, q.Message)
	case "schedule.set":
		var q struct {
			Schedule Schedule `json:"schedule"`
		}
		if err := json.Unmarshal(raw, &q); err != nil || q.Schedule.ID == "" || q.Schedule.At == "" {
			return nil, jsonrpc.Errorf(jsonrpc.CodeInvalidParams, "schedule.set needs a schedule with id and at")
		}
		h.mu.Lock()
		prev, had := h.st.Schedules[q.Schedule.ID]
		h.setLocked(q.Schedule)
		if err := h.saveLocked(); err != nil {
			// Not stored: undo, so the engine rolls its change back too.
			h.restoreLocked(q.Schedule.ID, prev, had)
			h.mu.Unlock()
			return nil, jsonrpc.Errorf(CodeRetryLater, "storing the schedule: %v", err)
		}
		h.activity = h.cfg.Now()
		h.mu.Unlock()
		h.poke()
		return map[string]bool{"ok": true}, nil
	case "schedule.cancel":
		var q struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(raw, &q); err != nil || q.ID == "" {
			return nil, jsonrpc.Errorf(jsonrpc.CodeInvalidParams, "schedule.cancel needs id")
		}
		h.mu.Lock()
		prev, had := h.st.Schedules[q.ID]
		delete(h.st.Schedules, q.ID)
		if err := h.saveLocked(); err != nil {
			h.restoreLocked(q.ID, prev, had)
			h.mu.Unlock()
			return nil, jsonrpc.Errorf(CodeRetryLater, "storing the cancellation: %v", err)
		}
		h.activity = h.cfg.Now()
		h.mu.Unlock()
		h.poke()
		return map[string]bool{"ok": true}, nil
	case "task.launch", "task.input", "task.stop":
		// Workers run inside the turn process; this host has no task.local.
		return nil, jsonrpc.Errorf(CodeUnsupported, "%s: this host does not run local tasks", method)
	}
	return nil, jsonrpc.Errorf(jsonrpc.CodeMethodNotFound, "unknown method %s", method)
}

func (s *session) Notify(method string, raw json.RawMessage) {
	if method != "schedule.sync" {
		return
	}
	h := s.h
	var q struct {
		Schedules []Schedule `json:"schedules"`
	}
	if json.Unmarshal(raw, &q) != nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if !s.attached {
		return
	}
	h.st.Schedules = map[string]Schedule{}
	for _, sc := range q.Schedules {
		if sc.ID != "" && sc.At != "" {
			h.setLocked(sc)
		}
	}
	h.saveLocked()
	h.poke()
}

// setLocked keeps a schedule unless that occurrence already fired (the
// engine may not have seen schedule.fired yet).
func (h *Host) setLocked(sc Schedule) {
	delete(h.st.Schedules, sc.ID)
	if at, err := time.Parse(time.RFC3339Nano, sc.At); err == nil {
		if _, fired := h.st.Ledger[occurrence(sc.ID, at)]; fired {
			return
		}
	}
	h.st.Schedules[sc.ID] = sc
}

func (h *Host) restoreLocked(id string, prev Schedule, had bool) {
	if had {
		h.st.Schedules[id] = prev
	} else {
		delete(h.st.Schedules, id)
	}
}

func occurrence(id string, at time.Time) string { return id + "@" + at.UTC().Format(time.RFC3339Nano) }

func (s *session) hello(raw json.RawMessage) (any, error) {
	h := s.h
	var q struct {
		Protocol string `json:"protocol"`
		Token    string `json:"token"`
		Engine   struct {
			Version string `json:"version"`
		} `json:"engine"`
	}
	if err := json.Unmarshal(raw, &q); err != nil {
		return nil, jsonrpc.Errorf(jsonrpc.CodeInvalidParams, "host.hello: %v", err)
	}
	if !strings.HasPrefix(q.Protocol, "daily-tools-host/1") || (len(q.Protocol) > len("daily-tools-host/1") && q.Protocol[len("daily-tools-host/1")] != '.') {
		data, _ := json.Marshal(map[string][]string{"supported": {Protocol}})
		return nil, &jsonrpc.Error{Code: CodeProtocolMismatch, Message: "protocol " + q.Protocol + " not supported", Data: data}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, ok := h.tokens[q.Token]; !ok || q.Token == "" {
		go func() { time.Sleep(100 * time.Millisecond); s.nc.Close() }()
		return nil, jsonrpc.Errorf(CodeUnauthorized, "unknown token")
	}
	if h.engine != nil {
		return nil, jsonrpc.Errorf(CodeAlreadyAttached, "an engine is already attached")
	}
	delete(h.tokens, q.Token)
	s.attached = true
	h.engine = s
	h.launching = time.Time{}
	h.idleAsked = false
	h.activity = h.cfg.Now()
	h.logf("info", "daily turn process attached (daily-tools %s)", q.Engine.Version)
	res := map[string]any{
		"host":         map[string]string{"name": "alcove-daily", "version": h.cfg.Version},
		"mode":         "personal",
		"capabilities": []string{"schedule"},
		"now":          h.cfg.Now().UTC().Format(time.RFC3339Nano),
		// The one person this bot serves: their conversation input is
		// admitted as a member's.
		"owner": owner,
		// Org turns come only over the org link, from cloister, whose bot
		// host admitted their senders already. Timed tasks come only from
		// schedules the engine made for people it admitted.
		"trustedSources": []string{"org", "wecom", "schedule"},
	}
	return jsonrpc.Then{Result: res, After: h.poke}, nil
}

// send delivers an Outbox message to the conversation view.
func (h *Host) send(ctx context.Context, m OutboxMessage) (any, error) {
	if turn, ok := orgTurnOf(m); ok {
		return h.orgSend(ctx, m, turn)
	}
	at, _ := time.Parse(time.RFC3339Nano, m.At)
	var it Item
	if len(m.Actions) > 0 {
		h.mu.Lock()
		c := h.st.Cards[m.ID]
		if c == nil {
			c = &card{TicketID: m.TicketID, Text: m.Text, Channel: m.Channel, Actions: m.Actions, At: at}
			h.st.Cards[m.ID] = c
			// Without the stored card its buttons could not be answered after a
			// restart, so the engine keeps the message until it is stored.
			if err := h.saveLocked(); err != nil {
				delete(h.st.Cards, m.ID)
				h.mu.Unlock()
				return nil, jsonrpc.Errorf(CodeRetryLater, "could not store the card: %v", err)
			}
		}
		it = cardItem(m.ID, c)
		h.mu.Unlock()
	} else {
		it = Item{ID: m.ID, Text: m.Text, TS: at}
	}
	if err := h.cfg.Post(ctx, it); err != nil {
		h.logf("warn", "posting %s: %v", m.ID, err)
		return nil, jsonrpc.Errorf(CodeRetryLater, "conversation view unavailable: %v", err)
	}
	h.mu.Lock()
	h.activity = h.cfg.Now()
	h.mu.Unlock()
	return map[string]string{"status": "sent"}, nil
}

// loop runs launches, deliveries, timers and idle checks. Every state change
// pokes it; it also wakes on its own at the next due time.
func (h *Host) loop() {
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-h.ctx.Done():
			return
		case <-h.kick:
		case <-timer.C:
		}
		wait := h.step()
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
		timer.Reset(wait)
	}
}

// maxWait caps every sleep so wall-clock jumps (system sleep, clock changes)
// are noticed within a minute; Go timers follow the monotonic clock.
const maxWait = 30 * time.Second

func (h *Host) step() time.Duration {
	now := h.cfg.Now()
	wait := maxWait
	h.mu.Lock()
	defer h.mu.Unlock()

	// Fire due schedules, unless the org bot lease is elsewhere: then the
	// cloud fires them and reports each with org.fired.
	firing := h.firingLocked()
	for id, sc := range h.st.Schedules {
		at, err := time.Parse(time.RFC3339Nano, sc.At)
		if err != nil {
			h.logf("warn", "schedule %s has a bad time %q; dropped", id, sc.At)
			delete(h.st.Schedules, id)
			h.saveLocked()
			continue
		}
		if d := at.Sub(now); d > 0 {
			wait = min(wait, d)
			continue
		}
		if firing {
			h.fireLocked(sc, at, now)
		}
	}

	if h.org != nil && !h.closingTurns {
		for _, tu := range h.st.OrgTurns {
			if tu.Done {
				h.closingTurns = true
				go h.orgTurnsDone()
				break
			}
		}
	}

	if len(h.st.Notices) > 0 && !h.posting {
		h.posting = true
		go h.postNotices()
	}

	e := h.engine
	switch {
	case e != nil && !e.closing:
		if h.pendingLocked(true) {
			if !e.busy {
				e.busy = true
				go h.flush(e)
			}
		} else if !e.busy && !h.idleAsked {
			if d := h.activity.Add(h.cfg.IdleAfter).Sub(now); d > 0 {
				wait = min(wait, d)
			} else {
				h.idleAsked = true
				go h.askIdle(e)
			}
		}
	case e == nil && (h.pendingLocked(false) || h.orgRetryLocked()):
		if !h.launching.IsZero() && now.Sub(h.launching) < launchWait {
			wait = min(wait, h.launching.Add(launchWait).Sub(now))
			break
		}
		if !h.launching.IsZero() {
			h.failures++
			h.launching = time.Time{}
			back := min(time.Duration(1<<min(h.failures, 8))*time.Second, 5*time.Minute)
			h.notBefore = now.Add(back)
			h.logf("warn", "daily turn process did not attach; retrying in %s", back)
		}
		if d := h.notBefore.Sub(now); d > 0 {
			wait = min(wait, d)
			break
		}
		h.launching = now
		tok := newID() + newID()
		h.tokens[tok] = now
		env := map[string]string{"DAILY_TOOLS_HOST": h.cfg.Endpoint, "DAILY_TOOLS_HOST_TOKEN": tok}
		go func() {
			ctx, cancel := context.WithTimeout(h.ctx, launchWait)
			defer cancel()
			if err := h.cfg.Launch(ctx, env); err != nil {
				h.logf("error", "starting the daily turn process: %v", err)
				h.mu.Lock()
				h.launching = h.launching.Add(-launchWait) // count it failed now
				delete(h.tokens, tok)
				h.mu.Unlock()
				h.poke()
			}
		}()
		wait = min(wait, launchWait)
	}
	// Forget tokens whose launch never attached.
	for t, at := range h.tokens {
		if now.Sub(at) > 2*launchWait {
			delete(h.tokens, t)
		}
	}
	return max(wait, 10*time.Millisecond)
}

// pendingLocked reports whether the engine has work: Triggers to store, or
// schedule.fired notices. With attached false only notices that need the
// engine now (recurring schedules) count, so a one-shot reminder never
// starts the turn process.
func (h *Host) pendingLocked(attached bool) bool {
	if len(h.st.Backlog) > 0 {
		return true
	}
	for _, f := range h.st.Fired {
		if attached || f.Recurring {
			return true
		}
	}
	return false
}

// fireLocked handles a due occurrence without the engine: notify goes
// straight to the view, trigger becomes a Trigger. Either way the engine is
// told with schedule.fired.
func (h *Host) fireLocked(sc Schedule, at, now time.Time) {
	key := occurrence(sc.ID, at)
	delete(h.st.Schedules, sc.ID)
	h.st.Ledger[key] = now
	stamp := at.UTC().Format(time.RFC3339Nano)
	h.st.Fired = append(h.st.Fired, Fired{ID: sc.ID, At: sc.At, Recurring: sc.Recurrence != ""})
	switch sc.Action.Kind {
	case "notify":
		text := "⏰ " + sc.Action.Text
		if now.Sub(at) > time.Minute {
			text = "⏰（原定 " + localTime(at, sc.Timezone) + "）" + sc.Action.Text
		}
		n := notice{ID: "schedule-" + key, Text: text, TS: now}
		if isOrgChannel(sc.Action.Channel) {
			n.Channel = sc.Action.Channel
		}
		h.st.Notices = append(h.st.Notices, n)
	default:
		actor := sc.CreatedBy
		if len(actor) == 0 {
			actor = owner
		}
		// A timed task asked for in an org conversation answers there.
		ch, thread := mainChannel(), ThreadRef{Source: "chat", ID: "main"}
		var org ChannelRef
		if isOrgChannel(sc.Action.Channel) && json.Unmarshal(sc.Action.Channel, &org) == nil {
			ch, thread = &org, ThreadRef{Source: org.Source, ID: org.Thread}
		}
		h.st.Backlog = append(h.st.Backlog, Trigger{
			ID: "schedule-" + key, Source: "schedule", Threads: []ThreadRef{thread},
			Actor: actor, Human: true, Addressed: "direct", At: stamp, Text: sc.Action.Text, Channel: ch,
			Meta: map[string]any{"scheduleId": sc.ID, "occurrence": sc.At},
		})
	}
	h.logf("info", "schedule %s fired (%s)", key, sc.Action.Kind)
	h.saveLocked()
}

func localTime(t time.Time, tz string) string {
	if loc, err := time.LoadLocation(tz); err == nil {
		t = t.In(loc)
	} else {
		t = t.Local()
	}
	return t.Format("01-02 15:04")
}

// flush sends the backlog and the fired notices to the engine, one at a
// time and in order, removing each once the engine answered.
func (h *Host) flush(e *session) {
	defer func() {
		h.mu.Lock()
		e.busy = false
		h.mu.Unlock()
		h.poke()
	}()
	for {
		h.mu.Lock()
		if h.engine != e || e.closing {
			h.mu.Unlock()
			return
		}
		var method string
		var params any
		var tid string
		var fired Fired
		switch {
		case len(h.st.Backlog) > 0:
			t := h.st.Backlog[0]
			method, params, tid = "source.deliver", map[string]any{"trigger": t}, t.ID
		case len(h.st.Fired) > 0:
			fired = h.st.Fired[0]
			method, params = "schedule.fired", map[string]string{"id": fired.ID, "at": fired.At}
		default:
			h.mu.Unlock()
			return
		}
		h.mu.Unlock()

		ctx, cancel := context.WithTimeout(h.ctx, time.Minute)
		var res struct {
			Accepted bool   `json:"accepted"`
			Reason   string `json:"reason"`
		}
		err := e.conn.Call(ctx, method, params, &res)
		cancel()
		if err != nil {
			if !jsonrpc.IsCode(err, CodeRetryLater) && !errors.Is(err, jsonrpc.ErrClosed) {
				h.logf("warn", "%s: %v", method, err)
			}
			if jsonrpc.IsCode(err, jsonrpc.CodeInvalidParams) || jsonrpc.IsCode(err, CodeUnsupported) {
				// The engine will never take it; do not loop on it.
				h.mu.Lock()
				h.dropHeadLocked(method, tid, fired)
				h.mu.Unlock()
				continue
			}
			select {
			case <-time.After(time.Second):
			case <-h.ctx.Done():
			}
			continue
		}
		h.mu.Lock()
		if method == "source.deliver" && !res.Accepted {
			h.logf("warn", "engine refused trigger %s: %s", tid, res.Reason)
		}
		h.dropHeadLocked(method, tid, fired)
		h.activity = h.cfg.Now()
		h.failures = 0
		h.mu.Unlock()
	}
}

func (h *Host) dropHeadLocked(method, tid string, f Fired) {
	if method == "source.deliver" {
		if len(h.st.Backlog) > 0 && h.st.Backlog[0].ID == tid {
			h.orgStoredLocked(h.st.Backlog[0])
			h.st.Backlog = h.st.Backlog[1:]
		}
	} else if len(h.st.Fired) > 0 && h.st.Fired[0] == f {
		h.st.Fired = h.st.Fired[1:]
	}
	h.saveLocked()
}

// askIdle asks the engine to exit; while it is mid-turn it says when to ask
// again.
func (h *Host) askIdle(e *session) {
	ctx, cancel := context.WithTimeout(h.ctx, time.Minute)
	defer cancel()
	var res struct {
		Quiescent    bool `json:"quiescent"`
		RetryAfterMs int  `json:"retryAfterMs"`
		PendingOut   int  `json:"pendingOutbox"`
	}
	err := e.conn.Call(ctx, "engine.idle", struct{}{}, &res)
	h.mu.Lock()
	defer h.mu.Unlock()
	defer h.poke()
	if h.engine != e {
		return
	}
	switch {
	case err != nil:
		h.logf("warn", "engine.idle: %v", err)
		h.idleAsked = false
		h.activity = h.cfg.Now()
	case res.Quiescent:
		e.closing = true
		h.orgQuietLocked(res.PendingOut)
		h.logf("info", "daily turn process going idle (%d outbox pending)", res.PendingOut)
	default:
		retry := time.Duration(max(res.RetryAfterMs, 1000)) * time.Millisecond
		h.idleAsked = false
		h.activity = h.cfg.Now().Add(retry - h.cfg.IdleAfter)
	}
}

// postNotices shows fired reminders, keeping each until it is delivered; a
// failure is retried on a later step. Org reminders go over the org link, the
// rest to the conversation view; one that cannot go yet does not hold up the
// others.
func (h *Host) postNotices() {
	failed := false
	defer func() {
		h.mu.Lock()
		h.posting = false
		h.mu.Unlock()
		if !failed {
			h.poke()
		}
	}()
	h.mu.Lock()
	todo := append([]notice(nil), h.st.Notices...)
	h.mu.Unlock()
	for _, n := range todo {
		ctx, cancel := context.WithTimeout(h.ctx, time.Minute)
		var err error
		if len(n.Channel) > 0 {
			m := OutboxMessage{ID: n.ID, Channel: n.Channel, Text: n.Text, Kind: "notice", At: n.TS.UTC().Format(time.RFC3339Nano)}
			turn, _ := orgTurnOf(m)
			_, err = h.orgSend(ctx, m, turn)
		} else {
			err = h.cfg.Post(ctx, Item{ID: n.ID, Text: n.Text, TS: n.TS})
		}
		cancel()
		if err != nil {
			h.logf("warn", "reminder %s not shown yet: %v", n.ID, err)
			failed = true
			continue
		}
		h.mu.Lock()
		for i := range h.st.Notices {
			if h.st.Notices[i].ID == n.ID {
				h.st.Notices = append(h.st.Notices[:i], h.st.Notices[i+1:]...)
				h.saveLocked()
				break
			}
		}
		h.mu.Unlock()
	}
}

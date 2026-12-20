package host

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"time"

	alcove "github.com/yiyiSmallti/precinct-dovetail/sdk/alcove-plugin-go"
	"github.com/yiyiSmallti/precinct-dovetail/sdk/alcove-plugin-go/jsonrpc"
)

// The org link (daily-org/1) is a local connection from another Alcove
// plugin, the cloister sidecar, that brings organisation bot turns to this
// engine while the device holds the bot lease (Charter protocols.md,
// "daily ↔ cloister org link"). The daily sidecar listens; cloister finds it
// through OrgLinkFile in the bot dir, rewritten with a fresh token on every
// start, and opens with org.hello. The org bot has no conversation of its
// own with the person: cloister notifies them through this one
// (orgitems.go). Requests:
//
//	cloister → daily: org.hello {protocol, token}, org.deliver {trigger, turn_id},
//	                  org.primary {active, origin?}, org.fired {id, at}, org.notify {item, issue?},
//	                  org.clear {keep_prefix}, org.replica.flush
//	daily → cloister: org.send {message, turn_id}, org.turn_done {turn_id},
//	                  org.action {id, action}, org.replica.push {changes},
//	                  org.replica.pull {after, limit} → {changes, last_seq},
//	                  org.replica.log.push {offset, events} → {ok, length?},
//	                  org.replica.log.pull {offset, limit} → {events, length}
//
// The org link is served by the host of the organisation's bot only, whose
// workspace is a directory of its own (bot-org): the person's own bot never
// sees org turns, and leaving the organisation deletes that directory's
// contents. The replica methods carry the workspace between the device and
// the cloud (replica.go).
const (
	OrgProtocol = "daily-org/1"
	OrgLinkFile = "org-link.json"
)

// orgSources are the Trigger sources an org turn may carry; the engine knows
// both kinds.
var orgSources = map[string]bool{"org": true, "wecom": true}

// orgTurn is a turn accepted from Cloister for delivery to the engine.
type orgTurn struct {
	// Pending counts triggers or the project command the engine has not taken.
	Pending int `json:"pending"`
	// Done is set after settlement; ordinary turns also accept an idle
	// reply. org.turn_done is then retried until Cloister answers.
	Done    bool      `json:"done,omitempty"`
	At      time.Time `json:"at"`
	Project bool      `json:"project,omitempty"` // requires engine.settled, even on older engines
}

// orgSession is the cloister connection.
type orgSession struct {
	h        *Host
	nc       net.Conn
	conn     *jsonrpc.Conn
	attached bool
	// primary is the last org.primary; nil until cloister sends one.
	primary *bool
}

// writeOrgLink publishes the endpoint and a fresh token for cloister.
func (h *Host) writeOrgLink() error {
	b, _ := json.Marshal(map[string]string{"protocol": OrgProtocol, "endpoint": h.cfg.OrgEndpoint, "token": h.orgToken})
	tmp := filepath.Join(h.cfg.BotDir, OrgLinkFile+".tmp")
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(h.cfg.BotDir, OrgLinkFile))
}

func (h *Host) acceptOrg() {
	for {
		nc, err := h.cfg.OrgListener.Accept()
		if err != nil {
			if h.ctx.Err() == nil && !errors.Is(err, net.ErrClosed) {
				h.logf("error", "org link endpoint: %v", err)
			}
			return
		}
		s := &orgSession{h: h, nc: nc}
		s.conn = jsonrpc.New(nc, nc, s)
		go func() {
			s.conn.Serve(h.ctx)
			nc.Close()
			h.mu.Lock()
			if h.org == s {
				h.org = nil
				h.logf("info", "org link closed; reminders fire here again")
			}
			h.mu.Unlock()
			h.poke()
		}()
	}
}

// firingLocked reports whether this device fires schedules: always for the
// person's own bot; for the org bot while this device holds the bot lease (as
// cloister last said, kept across restarts), once it caught up.
func (h *Host) firingLocked() bool {
	if h.cfg.OrgListener == nil {
		return true
	}
	if h.st.CatchUp {
		return false
	}
	if o := h.org; o != nil && o.primary != nil {
		return *o.primary
	}
	return h.st.OrgPrimary == nil || *h.st.OrgPrimary
}

func (s *orgSession) Notify(string, json.RawMessage) {}

func (s *orgSession) Request(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	h := s.h
	if method == "org.hello" {
		var q struct {
			Protocol string `json:"protocol"`
			Token    string `json:"token"`
		}
		if err := json.Unmarshal(raw, &q); err != nil {
			return nil, jsonrpc.Errorf(jsonrpc.CodeInvalidParams, "org.hello: %v", err)
		}
		if q.Protocol != OrgProtocol {
			data, _ := json.Marshal(map[string][]string{"supported": {OrgProtocol}})
			return nil, &jsonrpc.Error{Code: CodeProtocolMismatch, Message: "protocol " + q.Protocol + " not supported", Data: data}
		}
		h.mu.Lock()
		defer h.mu.Unlock()
		if q.Token == "" || q.Token != h.orgToken {
			go func() { time.Sleep(100 * time.Millisecond); s.nc.Close() }()
			return nil, jsonrpc.Errorf(CodeUnauthorized, "unknown token")
		}
		// A restarted cloister replaces its old connection.
		if old := h.org; old != nil && old != s {
			old.nc.Close()
		}
		s.attached = true
		h.org = s
		h.logf("info", "org link attached")
		return jsonrpc.Then{Result: map[string]any{"host": map[string]string{"name": "alcove-daily", "version": h.cfg.Version}}, After: h.poke}, nil
	}
	h.mu.Lock()
	ok := s.attached && h.org == s
	h.mu.Unlock()
	if !ok {
		return nil, jsonrpc.Errorf(CodeNotReady, "org.hello first")
	}
	switch method {
	case "org.project.command":
		return h.orgProjectCommand(raw)
	case "org.project.task_updates":
		return h.receiveProjectTaskUpdates(raw)
	case "org.project.local_events":
		return h.receiveProjectLocalEvents(raw)
	case "org.deliver":
		var q struct {
			Trigger Trigger `json:"trigger"`
			TurnID  string  `json:"turn_id"`
		}
		if err := json.Unmarshal(raw, &q); err != nil || q.Trigger.ID == "" || q.TurnID == "" {
			return nil, jsonrpc.Errorf(jsonrpc.CodeInvalidParams, "org.deliver needs a trigger with id and a turn_id")
		}
		if !orgSources[q.Trigger.Source] {
			return nil, jsonrpc.Errorf(jsonrpc.CodeInvalidParams, "org.deliver: source %q is not org or wecom", q.Trigger.Source)
		}
		return h.orgDeliver(q.Trigger, q.TurnID)
	case "org.primary":
		var q struct {
			Active *bool  `json:"active"`
			Origin string `json:"origin"`
			Member string `json:"member"`
		}
		if err := json.Unmarshal(raw, &q); err != nil || q.Active == nil {
			return nil, jsonrpc.Errorf(jsonrpc.CodeInvalidParams, "org.primary needs active")
		}
		h.mu.Lock()
		if (s.primary == nil && *q.Active) || (s.primary != nil && *s.primary != *q.Active) {
			h.route = newID()
		}
		s.primary = q.Active
		if q.Member != "" {
			h.st.OrgMember = q.Member
		}
		h.orgPrimaryLocked(*q.Active, q.Origin)
		h.logf("info", "org bot lease here: %v", *q.Active)
		h.mu.Unlock()
		h.poke()
		return map[string]bool{"ok": true}, nil
	case "org.fired":
		var q struct {
			ID string `json:"id"`
			At string `json:"at"`
		}
		at, err := time.Time{}, json.Unmarshal(raw, &q)
		if err == nil {
			at, err = time.Parse(time.RFC3339Nano, q.At)
		}
		if err != nil || q.ID == "" {
			return nil, jsonrpc.Errorf(jsonrpc.CodeInvalidParams, "org.fired needs id and an RFC 3339 at")
		}
		return h.orgFired(q.ID, q.At, at)
	case "org.notify":
		return h.orgNotify(ctx, raw)
	case "org.clear":
		return h.orgClear(ctx, raw)
	case "org.replica.flush":
		return h.replicaFlush(ctx)
	}
	return nil, jsonrpc.Errorf(jsonrpc.CodeMethodNotFound, "unknown method %s", method)
}

// orgDeliver stores an org Trigger for the engine, once per id.
func (h *Host) orgDeliver(t Trigger, turn string) (any, error) {
	var receipt *orgItem
	issue := t.Source == "org" && t.Human && t.Meta["cloisterSource"] == "project" && t.Meta["kind"] == "issue.assigned"
	if issue {
		h.issueOp.Lock()
		defer h.issueOp.Unlock()
		defer func() {
			if receipt != nil {
				h.postIssue(issueItemID(t.ID), receipt, receipt.Bot)
			}
		}()
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	key := "org:" + t.ID
	if _, seen := h.st.Inputs[key]; seen {
		return map[string]bool{"accepted": true, "duplicate": true}, nil
	}
	if t.Meta == nil {
		t.Meta = map[string]any{}
	}
	t.Meta["turnId"] = turn
	tu, had := h.st.OrgTurns[turn]
	var prev orgTurn
	if had {
		prev = *tu
	} else {
		tu = &orgTurn{At: h.cfg.Now()}
		h.st.OrgTurns[turn] = tu
	}
	tu.Pending++
	tu.Done = false
	h.st.Inputs[key] = h.cfg.Now()
	n := len(h.st.Backlog)
	h.st.Backlog = append(h.st.Backlog, t)
	if issue && h.st.OrgItems[issueItemID(t.ID)] == nil {
		title, _ := t.Meta["title"].(string)
		if title == "" {
			title = t.Text
		}
		receipt = &orgItem{Title: "收到新 Issue", Issue: title, Text: "你收到了「" + title + "」。我正在拟定方案，审核通过后才会开工。", At: h.cfg.Now(),
			Step: alcove.IssueReceived}
		receipt.IssueID, _ = t.Meta["issue_id"].(string)
		// A code Issue whose repository a member's bot takes is that bot's
		// before any plan (the engine pins it so): the person hears of it
		// in that bot's conversation, not in the Index chat. Any other
		// Issue is the organisation's Index's to route until it chooses an
		// executor, so its receipt stays here.
		if repo, _ := t.Meta["repo"].(string); t.Deliverable == "code" && repo != "" {
			if owner, ok := h.issueOwner("", repo); ok {
				receipt.Bot, receipt.BotName = owner.ID, owner.Name
				receipt.Text = "组织把 Issue「" + title + "」交给了" + owner.Name + "（仓库 " + repo + "）。组织的 Index 正在拟定方案，你审核通过后" + owner.Name + "才会开工。"
			}
		}
		if h.st.OrgItems == nil {
			h.st.OrgItems = make(map[string]*orgItem)
		}
		h.st.OrgItems[issueItemID(t.ID)] = receipt
	}
	if err := h.saveLocked(); err != nil {
		if receipt != nil {
			delete(h.st.OrgItems, issueItemID(t.ID))
			receipt = nil
		}
		// Not stored: undo, so cloister's resend is taken again.
		delete(h.st.Inputs, key)
		h.st.Backlog = h.st.Backlog[:n]
		if had {
			*tu = prev
		} else {
			delete(h.st.OrgTurns, turn)
		}
		return nil, jsonrpc.Errorf(CodeRetryLater, "storing the trigger: %v", err)
	}
	h.activity = h.cfg.Now()
	h.poke()
	return map[string]bool{"accepted": true, "duplicate": false}, nil
}

// orgFired records an occurrence the cloud already fired: it is not fired
// here, and the engine is told as if it had been.
func (h *Host) orgFired(id, stamp string, at time.Time) (any, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	key := occurrence(id, at)
	if _, done := h.st.Ledger[key]; done {
		return map[string]bool{"ok": true}, nil
	}
	prev, had := h.st.Schedules[id]
	fired := len(h.st.Fired)
	h.st.Ledger[key] = h.cfg.Now()
	// The engine hears of every reported occurrence, whether or not it is the
	// one this host holds now: it advances a recurrence past each.
	f := Fired{ID: id, At: stamp, Recurring: true}
	if had {
		if t, err := time.Parse(time.RFC3339Nano, prev.At); err == nil && t.Equal(at) {
			delete(h.st.Schedules, id)
			f = Fired{ID: id, At: prev.At, Recurring: prev.Recurrence != ""}
		}
	}
	h.st.Fired = append(h.st.Fired, f)
	if err := h.saveLocked(); err != nil {
		// Not stored: undo, so cloister's retry is taken again.
		delete(h.st.Ledger, key)
		h.restoreLocked(id, prev, had)
		h.st.Fired = h.st.Fired[:fired]
		return nil, jsonrpc.Errorf(CodeRetryLater, "storing the occurrence: %v", err)
	}
	h.poke()
	return map[string]bool{"ok": true}, nil
}

// replyRetry is how long replies left in the engine's Outbox wait for the
// engine to start again when nothing else wakes it.
const replyRetry = 10 * time.Minute

// orgRetryLocked reports whether the engine should start to send replies it
// left in its Outbox, whether they answer a turn or a timed task: as soon as
// the org link is up, and otherwise every replyRetry.
func (h *Host) orgRetryLocked() bool {
	return h.st.OrgReplyPending && (h.org != nil || h.cfg.Now().Sub(h.replyPendingAt) >= replyRetry)
}

// orgStoredLocked counts an org Trigger the engine stored.
func (h *Host) orgStoredLocked(t Trigger) {
	turn, _ := t.Meta["turnId"].(string)
	if tu := h.st.OrgTurns[turn]; tu != nil && tu.Pending > 0 {
		tu.Pending--
	}
}

// orgQuietLocked marks the turns whose Triggers were all stored as done: the
// engine just reported it has nothing in flight. Replies still waiting in its
// Outbox keep every turn open; they are sent after the next start.
func (h *Host) orgQuietLocked(pendingOutbox int) {
	if pendingOutbox > 0 {
		h.replyPendingAt = h.cfg.Now()
		if !h.st.OrgReplyPending {
			h.st.OrgReplyPending = true
			h.saveLocked()
		}
		// Not straight back: give the link a minute.
		h.notBefore = h.cfg.Now().Add(time.Minute)
		return
	}
	h.st.OrgReplyPending = false
	for _, tu := range h.st.OrgTurns {
		if tu.Pending == 0 && !tu.Project {
			tu.Done = true
		}
	}
	h.saveLocked()
}

// settleLocked starts an engine.settled probe once there are open turns
// whose inputs the engine has taken. It returns the next wake interval.
func (h *Host) settleLocked(e *session, now time.Time) time.Duration {
	if e.noSettle || e.settling || e.replaying {
		return maxWait
	}
	open := false
	for _, tu := range h.st.OrgTurns {
		if !tu.Done && tu.Pending == 0 && (!tu.Project || h.projectLinkActiveLocked()) {
			open = true
			break
		}
	}
	if !open {
		return maxWait
	}
	if d := e.settleAt.Sub(now); d > 0 {
		return d
	}
	e.settling = true
	go h.askSettled(e, h.handed, h.org)
	return maxWait
}

// askSettled asks the engine whether it is done with what it took (handed
// requests by then); if so, every org turn whose Triggers it stored is done.
func (h *Host) askSettled(e *session, handed int, org *orgSession) {
	ctx, cancel := context.WithTimeout(h.ctx, 30*time.Second)
	var res struct {
		Settled      bool `json:"settled"`
		RetryAfterMs int  `json:"retryAfterMs"`
	}
	err := e.conn.Call(ctx, "engine.settled", struct{}{}, &res)
	cancel()
	h.mu.Lock()
	defer h.mu.Unlock()
	defer h.poke()
	e.settling = false
	if h.engine != e || e.route != h.route || h.org != org {
		return
	}
	now := h.cfg.Now()
	switch {
	case jsonrpc.IsCode(err, jsonrpc.CodeMethodNotFound) || jsonrpc.IsCode(err, CodeUnsupported):
		// Older engines can still close ordinary turns through engine.idle.
		e.noSettle = true
		h.logf("info", "the daily engine cannot say when it settled; ordinary org turns close when it goes idle")
	case err != nil:
		if !errors.Is(err, jsonrpc.ErrClosed) {
			h.logf("warn", "engine.settled: %v", err)
		}
		e.settleAt = now.Add(time.Second)
	case e.busy || h.handed != handed:
		// Another handoff overlapped this probe. Ask again after delivery.
	case !res.Settled:
		e.settleAt = now.Add(time.Duration(max(res.RetryAfterMs, 250)) * time.Millisecond)
	default:
		if err := h.storeSettledTurnsLocked(now); err != nil {
			h.logf("warn", "storing settled org turns: %v", err)
			e.settleAt = now.Add(time.Second)
		}
	}
}

func (h *Host) storeSettledTurnsLocked(now time.Time) error {
	repliesPending := h.st.OrgReplyPending
	h.st.OrgReplyPending = false
	var turns []*orgTurn
	var receipts []string
	projectActive := h.projectLinkActiveLocked()
	for id, turn := range h.st.OrgTurns {
		if turn.Done || turn.Pending != 0 || (turn.Project && !projectActive) {
			continue
		}
		turn.Done = true
		turns = append(turns, turn)
		if turn.Project {
			key := projectSettledPrefix + id
			if _, exists := h.st.Inputs[key]; !exists {
				h.st.Inputs[key] = now
				receipts = append(receipts, key)
			}
		}
	}
	if err := h.saveLocked(); err != nil {
		for _, turn := range turns {
			turn.Done = false
		}
		for _, key := range receipts {
			delete(h.st.Inputs, key)
		}
		h.st.OrgReplyPending = repliesPending
		return err
	}
	return nil
}

// orgSend hands an Outbox message for an org channel to cloister.
func (h *Host) orgSend(ctx context.Context, m OutboxMessage, turn string) (any, error) {
	h.mu.Lock()
	o := h.org
	h.mu.Unlock()
	if o == nil {
		return nil, jsonrpc.Errorf(CodeRetryLater, "the org link is not connected")
	}
	var res struct {
		Status string `json:"status"`
		Reason string `json:"reason"`
	}
	if err := o.conn.Call(ctx, "org.send", map[string]any{"message": m, "turn_id": turn}, &res); err != nil {
		if jsonrpc.IsCode(err, CodeRetryLater) || errors.Is(err, jsonrpc.ErrClosed) || errors.Is(err, context.DeadlineExceeded) {
			return nil, jsonrpc.Errorf(CodeRetryLater, "org link: %v", err)
		}
		return nil, err
	}
	if res.Status == "" {
		res.Status = "sent"
	}
	h.mu.Lock()
	h.activity = h.cfg.Now()
	h.mu.Unlock()
	return res, nil
}

// orgTurnsDone tells cloister about finished turns, keeping each until
// answered.
func (h *Host) orgTurnsDone() {
	defer func() {
		h.mu.Lock()
		h.closingTurns = false
		h.mu.Unlock()
	}()
	for {
		h.mu.Lock()
		o, turn := h.org, ""
		for id, tu := range h.st.OrgTurns {
			if tu.Done && (!tu.Project || h.projectLinkActiveLocked()) {
				turn = id
				break
			}
		}
		h.mu.Unlock()
		if o == nil || turn == "" {
			return
		}
		ctx, cancel := context.WithTimeout(h.ctx, 30*time.Second)
		err := o.conn.Call(ctx, "org.turn_done", map[string]string{"turn_id": turn}, nil)
		cancel()
		if err != nil {
			h.logf("warn", "org.turn_done %s: %v", turn, err)
			return
		}
		h.mu.Lock()
		if tu := h.st.OrgTurns[turn]; tu != nil && tu.Done {
			delete(h.st.OrgTurns, turn)
			h.saveLocked()
			h.logf("info", "org turn %s closed", turn)
		}
		h.mu.Unlock()
	}
}

// isOrgChannel reports whether a channel is an org conversation rather than
// the person's own (the conversation view or private IM).
func isOrgChannel(raw json.RawMessage) bool {
	var ch ChannelRef
	return len(raw) > 0 && json.Unmarshal(raw, &ch) == nil && ch.Source != "" && ch.Source != "chat" && ch.Source != larkSource && !isIM(ch.Source)
}

// orgTurnOf reads the turn of an Outbox message bound for an org channel; ok
// is false for the conversation view. A reminder carries the turn it was
// asked in, which may be long closed; cloister routes it by its channel.
func orgTurnOf(m OutboxMessage) (turn string, ok bool) {
	if !isOrgChannel(m.Channel) {
		return "", false
	}
	var ch ChannelRef
	json.Unmarshal(m.Channel, &ch)
	return ch.Address["turnId"], true
}

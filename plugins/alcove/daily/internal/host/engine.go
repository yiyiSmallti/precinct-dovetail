package host

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/yiyiSmallti/precinct-dovetail/sdk/alcove-plugin-go/jsonrpc"
)

// session is one engine connection.
type session struct {
	ensureMu sync.Mutex // an older ensure must not overwrite a newer handle
	// A replaced process can still send a terminal idle. The connection
	// that used it owns that event for as long as it remains attached.
	agentRuntimes map[string]bool
	runtimeID     string // protected by Host.mu; only valid for this connection
	h             *Host
	nc            net.Conn
	conn          *jsonrpc.Conn
	attached      bool   // hello succeeded
	closing       bool   // engine.idle answered quiescent
	busy          bool   // a flush is running
	route         string // Host.route when it attached
	// replaying is set from a replicating hello until the engine replayed
	// the stream: before that it pushes nothing (replica.go).
	replaying bool
	// settling is set while an engine.settled request runs; settleAt paces
	// them; noSettle is set for an engine that cannot answer it (org.go).
	settling bool
	settleAt time.Time
	noSettle bool
	// A queued project command stays on disk for the next engine if this one
	// does not implement it. Ordinary work can still settle in this session.
	noProjectCommands bool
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
	if s.replaying && h.replicatingLocked() && !h.st.Settle {
		// It may have changed things it could not push (it ran without the
		// stream, offline say): it starts again to replay and push them.
		h.st.Settle = true
		h.saveLocked()
	}
	if s.closing {
		h.st.EngineOpen = false
		h.saveLocked()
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
	case "agent.ensure", "agent.prompt", "agent.cancel":
		return s.agent(ctx, method, raw)
	case "channel.send":
		var q struct {
			Message OutboxMessage `json:"message"`
		}
		if err := json.Unmarshal(raw, &q); err != nil || q.Message.ID == "" {
			return nil, jsonrpc.Errorf(jsonrpc.CodeInvalidParams, "channel.send needs a message")
		}
		return h.send(ctx, q.Message)
	case "card.create":
		return h.createCard(ctx, raw)
	case "workspace.list", "workspace.create":
		return h.workspaces(ctx, method, raw)
	case "card.update":
		return h.updateCardFromEngine(raw)
	case "card.check":
		return h.checkCardFromEngine(raw)
	case "bot.make":
		return h.makeBot(ctx, raw)
	case "replica.push":
		return h.replicaPush(ctx, raw)
	case "replica.log.push", "replica.log.pull":
		return h.replicaLog(ctx, method, raw)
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
		h.changedLocked()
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
		h.changedLocked()
		h.activity = h.cfg.Now()
		h.mu.Unlock()
		h.poke()
		return map[string]bool{"ok": true}, nil
	case "worktree.commit", "worktree.publish", "worktree.restore", "pr.status":
		if h.cfg.Worktree == nil || !h.localTasks() || h.cfg.OrgListener != nil {
			return nil, jsonrpc.Errorf(CodeUnsupported, "%s: this host delivers no coding tasks", method)
		}
		h.mu.Lock()
		h.activity = h.cfg.Now()
		h.mu.Unlock()
		out, err := h.cfg.Worktree(ctx, method, raw)
		if err != nil {
			return nil, err
		}
		return out, nil
	case "project.capability":
		return h.forwardProjectTask(ctx, s, "index-capability", raw)
	case "issue.draft":
		return h.forwardProjectTask(ctx, s, "issue-draft", raw)
	case "task.launch", "task.input", "task.stop":
		if h.cfg.OrgListener != nil {
			return h.projectTask(ctx, s, method, raw)
		}
		if !h.localTasks() {
			return nil, jsonrpc.Errorf(CodeUnsupported, "%s: this host does not run local tasks", method)
		}
		var res any
		var err error
		switch method {
		case "task.launch":
			res, err = h.launch(raw)
		case "task.input":
			res, err = h.input(ctx, raw)
		default:
			res, err = h.stop(ctx, raw)
		}
		if err != nil {
			return nil, jsonrpc.Errorf(jsonrpc.CodeInvalidParams, "%v", err)
		}
		return res, nil
	}
	return nil, jsonrpc.Errorf(jsonrpc.CodeMethodNotFound, "unknown method %s", method)
}

func (s *session) Notify(method string, raw json.RawMessage) {
	h := s.h
	if method == "ticket.changed" {
		if !s.attached {
			return
		}
		h.ticketChanged(raw)
		return
	}
	if method == "memory.sync" {
		var q struct {
			Memories []Memory `json:"memories"`
		}
		if json.Unmarshal(raw, &q) != nil {
			return
		}
		h.mu.Lock()
		defer h.mu.Unlock()
		if !s.attached {
			return
		}
		// One added on the page whose creation is still queued is not in
		// the engine's list yet: it stays, so it shows and a forget of its
		// day finds it.
		var pending []Memory
		for _, m := range h.st.Memories {
			if strings.HasPrefix(m.ID, "pending-") && h.removingLocked("memory-edit", strings.TrimPrefix(m.ID, "pending-")) {
				pending = append(pending, m)
			}
		}
		h.st.Memories = pending
		for _, m := range q.Memories {
			if m.ID != "" && !h.removingLocked("memory", m.ID) && !h.forgettingDayLocked(m.At) {
				h.st.Memories = append(h.st.Memories, m)
			}
		}
		h.saveLocked()
		h.changedLocked()
		return
	}
	if method == "diary.sync" {
		h.mu.Lock()
		defer h.mu.Unlock()
		if s.attached {
			h.diarySyncedLocked(raw)
		}
		return
	}
	if method == "backfill.progress" {
		h.mu.Lock()
		defer h.mu.Unlock()
		if s.attached {
			h.backfillProgressLocked(raw)
		}
		return
	}
	if method == "profile.sync" || method == "persona.proposed" || method == "automation.proposed" {
		h.mu.Lock()
		defer h.mu.Unlock()
		if !s.attached || h.cfg.Personal == nil {
			return
		}
		if method == "profile.sync" {
			h.profileSyncedLocked(raw)
		} else {
			h.learnProposedLocked(method, raw)
		}
		return
	}
	if method == "memory.tidied" || method == "skill.proposed" {
		h.mu.Lock()
		defer h.mu.Unlock()
		if !s.attached {
			return
		}
		if method == "memory.tidied" {
			h.tidiedLocked(raw)
		} else {
			h.proposedLocked(raw)
		}
		return
	}
	if method == "todo.sync" {
		var q struct {
			Todos []Todo `json:"todos"`
		}
		if json.Unmarshal(raw, &q) != nil {
			return
		}
		h.mu.Lock()
		defer h.mu.Unlock()
		if !s.attached {
			return
		}
		h.syncTodosLocked(q.Todos)
		h.saveLocked()
		h.changedLocked()
		return
	}
	if method != "schedule.sync" {
		return
	}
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
	h.changedLocked()
	h.poke()
}

// setLocked keeps a schedule unless that occurrence already fired (the
// engine may not have seen schedule.fired yet) or the person removed it.
func (h *Host) setLocked(sc Schedule) {
	delete(h.st.Schedules, sc.ID)
	if h.removingLocked("schedule", sc.ID) {
		return
	}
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
		Replica struct {
			Applied int64 `json:"applied"`
		} `json:"replica"`
	}
	if err := json.Unmarshal(raw, &q); err != nil {
		return nil, jsonrpc.Errorf(jsonrpc.CodeInvalidParams, "host.hello: %v", err)
	}
	if !strings.HasPrefix(q.Protocol, "daily-tools-host/1") || (len(q.Protocol) > len("daily-tools-host/1") && q.Protocol[len("daily-tools-host/1")] != '.') {
		data, _ := json.Marshal(map[string][]string{"supported": {Protocol}})
		return nil, &jsonrpc.Error{Code: CodeProtocolMismatch, Message: "protocol " + q.Protocol + " not supported", Data: data}
	}
	// The first turn already speaks as the SOUL (soul.go).
	h.waitIdentity()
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
	s.route = h.route
	h.engine = s
	h.launching = time.Time{}
	h.idleAsked = false
	h.activity = h.cfg.Now()
	if !h.st.EngineOpen {
		h.st.EngineOpen = true
		h.saveLocked()
	}
	h.logf("info", "daily turn process attached (daily-tools %s)", q.Engine.Version)
	caps := []string{"schedule", "memory", "todo", "tidy"}
	if h.cfg.UpsertPanelTask != nil || h.cfg.UpdateCard != nil || h.cfg.OrgListener != nil {
		caps = append(caps, "tickets")
	}
	if h.cfg.CreateCard != nil {
		caps = append(caps, "cards")
	}
	if h.cfg.ListWorkspaces != nil && h.cfg.CreateWorkspace != nil {
		caps = append(caps, "workspaces")
	}
	if h.cfg.MakeBot != nil {
		caps = append(caps, "botmaker")
	}
	if h.cfg.OrgListener != nil {
		caps = append(caps, "task.project", "issues.draft", "cloister.capabilities")
	}
	if h.localTasks() {
		caps = append(caps, "task.local")
		if h.cfg.PromptTask != nil && h.cfg.OrgListener == nil {
			caps = append(caps, "task.resume")
		}
		if h.cfg.Worktree != nil {
			// Coding tasks (ADR 0011): worktrees from the remote's default
			// branch, the host's commit, publish and pull request status.
			// With IssuesOnly only those (`worktree`), without code_task.
			if h.cfg.IssuesOnly {
				caps = append(caps, "worktree")
			} else {
				caps = append(caps, "code")
			}
		}
	}
	if h.cfg.Personal != nil {
		caps = append(caps, "learn")
	}
	// Org turns come from a host that already admitted the sender. The
	// personal host verifies private chat owners before delivering anything.
	trustedSources := []string{"org", "wecom", "schedule", larkSource}
	confirmSources := []string{"chat"}
	if h.cfg.IM != nil && h.cfg.OrgListener == nil {
		trustedSources = append(trustedSources, QQ, WeChat)
		// These private conversations use Alcove cards for native consent.
		confirmSources = append(confirmSources, QQ, WeChat)
	}
	res := map[string]any{
		"host":           map[string]string{"name": "alcove-daily", "version": h.cfg.Version},
		"mode":           "personal",
		"capabilities":   caps,
		"now":            h.cfg.Now().UTC().Format(time.RFC3339Nano),
		"owner":          owner,
		"trustedSources": trustedSources,
		"confirmSources": confirmSources,
		"persona":        h.personaTextLocked(),
		// ADR 0008: this host is the person's device; the cloud form is
		// Cloister's bothost, which sends "cloud".
		"primary": "device",
	}
	if contacts := h.contactsLocked(); len(contacts) > 0 {
		res["contacts"] = contacts
	}
	// The groups the bot works in (T19); a hello carries the current list,
	// so none is left to send.
	if rooms := h.roomsLocked(); len(rooms) > 0 {
		res["rooms"] = rooms
	}
	h.roomsSent, h.st.RoomsPending = h.roomsLocked(), nil
	// ADR 0010 决定 4: the person's own messages, here and in their private
	// chats, are a conversation with the main Session. Not for the org's bot.
	if h.cfg.OrgListener == nil {
		res["conversation"] = true
	}
	if h.cfg.Agents != nil {
		res["capabilities"] = append(caps, "agents")
		res["agents"] = map[string]any{"kind": "index", "models": []string{"default", "tool"}}
	}
	// The executors the engine may pick (F-1): id = kind, label = title;
	// only ready ones; empty while local execution is disabled.
	if h.cfg.Executors != nil {
		if list, err := h.cfg.Executors(context.Background()); err == nil {
			res["executors"] = list
		} else {
			h.logf("warn", "runtime.providers for hello: %v", err)
		}
	}
	if h.st.PersonaPending {
		h.st.PersonaPending = false
		h.saveLocked()
	}
	if h.replicatingLocked() {
		// The engine holds its work until it replayed the stream (replica.go).
		res["replica"] = map[string]string{"origin": h.st.ReplicaOrigin}
		s.replaying = true
		applied := q.Replica.Applied
		return jsonrpc.Then{Result: res, After: func() { h.poke(); go h.catchUp(s, applied) }}, nil
	}
	return jsonrpc.Then{Result: res, After: h.poke}, nil
}

// send delivers an Outbox message to the conversation view.
func (h *Host) send(ctx context.Context, m OutboxMessage) (any, error) {
	if turn, ok := orgTurnOf(m); ok {
		return h.orgSend(ctx, m, turn)
	}
	if ch, ok := imChannel(m.Channel); ok {
		return h.imSend(ctx, m, ch)
	}
	if ch, ok := larkChannel(m.Channel); ok {
		if !answerable(m.Actions) {
			return h.larkSend(ctx, m, ch)
		}
		// Feishu gets the text and is told to answer in Alcove, so the card
		// is stored and shown there first; a retry shows it again in place.
		if _, err := h.post(ctx, m); err != nil {
			return nil, err
		}
		if _, err := h.larkSend(ctx, m, ch); err != nil {
			return nil, err
		}
		return map[string]string{"status": "sent"}, nil
	}
	return h.post(ctx, m)
}

// answerable reports whether actions has buttons to answer, not only links.
func answerable(actions []MessageAction) bool {
	for _, a := range actions {
		if a.Kind != "deeplink" {
			return true
		}
	}
	return false
}

// post shows m in the conversation view, as a card when it has actions.
func (h *Host) post(ctx context.Context, m OutboxMessage) (any, error) {
	at, _ := time.Parse(time.RFC3339Nano, m.At)
	var it Item
	if len(m.Actions) > 0 {
		h.mu.Lock()
		c := h.st.Cards[m.ID]
		if c == nil {
			c = &card{TicketID: m.TicketID, Text: m.Text, Channel: m.Channel, Actions: m.Actions, Settlement: m.Settlement, At: at}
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

// reopenTries bounds the starts for an engine that went away without going
// idle (state EngineOpen): one that keeps crashing waits for real work.
const reopenTries = 5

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
			if tu.Done && (!tu.Project || h.projectLinkActiveLocked()) {
				h.closingTurns = true
				go h.orgTurnsDone()
				break
			}
		}
	}

	wait = min(wait, h.briefLocked(now))
	wait = min(wait, h.tidyLocked(now))
	wait = min(wait, h.snoozesLocked(now))
	wait = min(wait, h.panelSweepLocked(now))
	wait = min(wait, h.retryAdoptsLocked(now))

	if len(h.st.Notices) > 0 && !h.posting {
		h.posting = true
		go h.postNotices()
	}
	h.pushCardsLocked()

	e := h.engine
	switch {
	case e != nil && !e.closing && e.route != h.route:
		// The engine started on a model route that may no longer be the one
		// it must use (the org bot moved to or from this device, or the
		// organisation is gone): no more work goes to it, it is asked to
		// exit, and the next start asks Alcove for the route again.
		if !e.busy && !h.idleAsked {
			if d := h.rerouteAt.Sub(now); d > 0 {
				wait = min(wait, d)
			} else {
				h.idleAsked = true
				h.rerouteAt = now.Add(time.Second)
				h.logf("info", "the daily turn process is restarted on its new route")
				go h.askIdle(e)
			}
		}
	case e != nil && !e.closing:
		if h.pendingLocked(true) {
			if !e.busy {
				e.busy = true
				go h.flush(e)
			}
		} else if !e.busy {
			wait = min(wait, h.settleLocked(e, now))
			if !h.idleAsked && (e.noSettle || !h.projectAwaitingSettleLocked()) {
				if d := h.activity.Add(h.cfg.IdleAfter).Sub(now); d > 0 {
					wait = min(wait, d)
				} else {
					h.idleAsked = true
					go h.askIdle(e)
				}
			}
		}
	case e == nil && (h.wanted > 0 || h.pendingLocked(false) || h.orgRetryLocked() || h.catchUpLocked() || h.projectAwaitingSettleLocked() ||
		(h.st.EngineOpen && h.failures < reopenTries)):
		if !h.launching.IsZero() && now.Sub(h.launching) < launchWait {
			wait = min(wait, h.launching.Add(launchWait).Sub(now))
			break
		}
		if !h.launching.IsZero() {
			h.launchCancel()
			clear(h.tokens)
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
		if h.launchCancel != nil {
			h.launchCancel()
		}
		ctx, cancel := context.WithCancel(h.ctx)
		h.launchCancel = cancel
		h.wg.Add(1)
		go func() {
			defer h.wg.Done()
			defer cancel()
			err := h.cfg.Launch(ctx, env)
			h.mu.Lock()
			defer h.mu.Unlock()
			// An attached engine consumes its token; detach handles its exit.
			if _, pending := h.tokens[tok]; pending && err != nil && ctx.Err() == nil {
				h.logf("error", "starting the daily turn process: %v", err)
				h.launching = now.Add(-launchWait)
				delete(h.tokens, tok)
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
	if len(h.st.Backlog) > 0 || h.pendingProjectCommandLocked() || len(h.projectUpdates) > 0 ||
		len(h.st.Removals) > 0 || len(h.st.CardReturns) > 0 || len(h.st.TaskEvents) > 0 || len(h.st.Settled) > 0 || len(h.st.CardStops) > 0 || len(h.st.CodeCalls) > 0 ||
		(attached && h.st.PersonaPending) || h.st.RoomsPending != nil {
		return true
	}
	for _, f := range h.st.Fired {
		if attached || f.Recurring || h.handingOver {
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
	// A wake is the engine's own: nobody is reminded and no Trigger is
	// made, but the engine is started to hear schedule.fired (ADR 0011:
	// coding tasks wait for CI this way).
	wake := sc.Action.Kind == "wake"
	h.st.Fired = append(h.st.Fired, Fired{ID: sc.ID, At: sc.At, Recurring: sc.Recurrence != "" || wake})
	switch sc.Action.Kind {
	case "wake":
	case "notify":
		late := ""
		if now.Sub(at) > time.Minute {
			late = localTime(at, sc.Timezone)
		}
		if !isOrgChannel(sc.Action.Channel) {
			// A reminder card; asked for in Feishu, it is also sent there.
			var asked string
			if lc, ok := larkChannel(sc.Action.Channel); ok {
				asked = lc.Address["chatId"]
			}
			h.remindLocked("schedule-"+key, sc.Action.Text, late, h.reminderChatLocked(asked), now)
			break
		}
		text := "⏰ " + sc.Action.Text
		if late != "" {
			text = "⏰（原定 " + late + "）" + sc.Action.Text
		}
		id := "schedule-" + key
		if member := h.st.OrgMember; member != "" {
			// Bothost's bot_outbox deduplicates by member and message id. Match
			// its Date.toISOString() and digest even when RFC3339Nano omits zeros.
			iso := at.UTC().Format("2006-01-02T15:04:05.000Z")
			digest := sha256.Sum256([]byte(member + "|" + sc.ID + "|" + iso))
			id = "out_sched_" + hex.EncodeToString(digest[:16])
		}
		h.st.Notices = append(h.st.Notices, notice{ID: id, Text: text, TS: now, Channel: sc.Action.Channel})
	default:
		actor := sc.CreatedBy
		if len(actor) == 0 {
			actor = owner
		}
		// A timed task asked for in an org conversation or in Feishu answers
		// there. Outside org it has a thread of its own, like the briefing:
		// on the conversation's thread it would be taken as a follow-up of
		// tasks started there and wake them.
		ch, thread := mainChannel(), ThreadRef{Source: "schedule", ID: key}
		var other ChannelRef
		if isOrgChannel(sc.Action.Channel) && json.Unmarshal(sc.Action.Channel, &other) == nil {
			ch, thread = &other, ThreadRef{Source: other.Source, ID: other.Thread}
		} else if lc, ok := larkChannel(sc.Action.Channel); ok {
			// Not a reply to the message that asked: a new message to the chat.
			lc.Address = map[string]string{"chatId": lc.Address["chatId"]}
			ch = &lc
		}
		if thread.Source == "schedule" {
			ch = routed(ch, thread)
		}
		h.st.Backlog = append(h.st.Backlog, Trigger{
			ID: "schedule-" + key, Source: "schedule", Threads: []ThreadRef{thread},
			Actor: actor, Human: true, Addressed: "direct", At: stamp, Text: sc.Action.Text, Channel: ch,
			Meta: map[string]any{"scheduleId": sc.ID, "occurrence": sc.At},
		})
	}
	h.logf("info", "schedule %s fired (%s)", key, sc.Action.Kind)
	h.changedLocked() // the reminders page lists schedules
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
		if h.engine != e || e.closing || e.route != h.route {
			h.mu.Unlock()
			return
		}
		var method string
		var params any
		var tid string
		var fired Fired
		var updateSeq int64
		switch {
		// Before the backlog: a card that came back after it was stopped must
		// not land on the old round's Ticket, still live on its thread.
		case len(h.st.CardStops) > 0:
			// Named apart from an org project's thread.stop, which is
			// settled differently; sent as thread.stop.
			c := h.st.CardStops[0]
			method, tid = "card.stop", c.Card
			params = map[string]any{"thread": cardThread(c.Card), "reason": c.Reason, "expectedTriggerId": c.Trigger}
		case h.st.PersonaPending:
			// Before any turn, so the next one already speaks as the new SOUL.
			text := h.personaTextLocked()
			method, params, tid = "persona.set", map[string]string{"text": text}, text
		case h.st.RoomsPending != nil:
			// Right after the persona: the main Session's prompt reads the
			// rooms at each request, so the next turn already knows them.
			method, params, tid = "rooms.changed", map[string]any{"rooms": *h.st.RoomsPending}, roomsKey(*h.st.RoomsPending)
		case h.forgetQueuedLocked() >= 0:
			// 「忘掉这一天」 before any message: a conversation that came
			// after it must not start with the day still in the context.
			r := h.st.Removals[h.forgetQueuedLocked()]
			method, params = removalCall(r)
			tid = removalTID(r)
		case len(h.st.Backlog) > 0:
			t := h.st.Backlog[0]
			method, params, tid = "source.deliver", map[string]any{"trigger": t}, t.ID
		case h.pendingProjectCommandLocked():
			command := h.st.OrgProjectCommands[0]
			method, params, tid = command.Method, command.Params, command.TurnID
		case len(h.projectUpdates) > 0:
			update := h.projectUpdates[0]
			method, updateSeq = "task.update", update.Seq
			params = map[string]any{"taskId": update.TaskID, "ticketId": update.TicketID, "event": update.Event, "requireReplica": true}
		case len(h.st.Fired) > 0:
			fired = h.st.Fired[0]
			method, params = "schedule.fired", map[string]string{"id": fired.ID, "at": fired.At}
		case len(h.st.Removals) > 0:
			r := h.st.Removals[0]
			method, params = removalCall(r)
			tid = removalTID(r)
			if r.Kind == "memory-edit" && !r.Sent {
				// Kept before it goes: a deletion meanwhile must know the
				// engine may write it even if no answer ever comes.
				h.st.Removals[0].Sent = true
				h.saveLocked()
			}
		case len(h.st.CardReturns) > 0:
			r := h.st.CardReturns[0]
			method, tid = "plan.update", r.ID
			params = map[string]any{"id": r.TicketID, "change": map[string]any{"kind": "acceptance-return", "text": r.Text, "returnKey": r.ID}}
		case len(h.st.TaskEvents) > 0:
			u := h.st.TaskEvents[0]
			method, params, tid = "task.update", u, u.Event["id"].(string)
		case len(h.st.Settled) > 0:
			c := h.st.Settled[0]
			method, params, tid = "action.settled", c, c.MessageID
		case len(h.st.CodeCalls) > 0:
			c := h.st.CodeCalls[0]
			method, params, tid = c.Method, c.Params, c.ID
		default:
			h.mu.Unlock()
			return
		}
		if method == "source.deliver" {
			h.delivering = tid
		}
		h.sending = tid
		h.mu.Unlock()

		ctx, cancel := context.WithTimeout(h.ctx, time.Minute)
		var res struct {
			Accepted   bool     `json:"accepted"`
			Applied    bool     `json:"applied"`
			Reason     string   `json:"reason"`
			OK         bool     `json:"ok"`
			Replicated bool     `json:"replicated"`
			Ended      []string `json:"ended"`
			Memory     struct {
				ID string `json:"id"`
			} `json:"memory"` // memory.edit: the memory as written
			Export *MemoryExport `json:"export"` // memory.export
		}
		wire := method
		if method == "card.stop" {
			wire = "thread.stop"
		}
		err := e.conn.Call(ctx, wire, params, &res)
		cancel()
		h.mu.Lock()
		h.delivering, h.sending = "", ""
		h.mu.Unlock()
		command := method == "thread.closed" || method == "thread.stop"
		if err == nil && command {
			if res.Ended == nil {
				err = errors.New("the engine did not acknowledge the project command")
			} else {
				h.mu.Lock()
				err = h.finishProjectCommandLocked(tid)
				h.mu.Unlock()
			}
		}
		if err == nil && updateSeq != 0 {
			if !res.OK || !res.Replicated {
				err = errors.New("the engine did not confirm replication of the project task update")
			} else {
				_, err = h.forwardProjectTask(h.ctx, e, "updates/ack", map[string]int64{"seq": updateSeq})
			}
		}
		if err != nil {
			if method == "plan.update" && !jsonrpc.IsCode(err, CodeRetryLater) && !errors.Is(err, jsonrpc.ErrClosed) {
				// An engine that refuses or does not know acceptance-return:
				// turn the return into ask for the person instead of losing it.
				h.mu.Lock()
				h.cardReturnRefusedLocked(tid, err.Error())
				h.dropHeadLocked(method, tid, fired)
				h.mu.Unlock()
				continue
			}
			if command && (jsonrpc.IsCode(err, jsonrpc.CodeMethodNotFound) || jsonrpc.IsCode(err, CodeUnsupported)) {
				h.mu.Lock()
				e.noProjectCommands = true
				h.mu.Unlock()
				h.logf("warn", "%s: this engine does not support the queued project command: %v", method, err)
				continue
			}
			if !jsonrpc.IsCode(err, CodeRetryLater) && !errors.Is(err, jsonrpc.ErrClosed) {
				h.logf("warn", "%s: %v", method, err)
			}
			if !command && updateSeq == 0 && (jsonrpc.IsCode(err, jsonrpc.CodeInvalidParams) || jsonrpc.IsCode(err, CodeUnsupported) ||
				(method == "persona.set" || method == "memory.edit" || method == "history.forget" || method == "history.personal" || method == "memory.export" ||
					method == "code.start" || method == "code.resume" || method == "code.input" || method == "code.stop" || method == "rooms.changed") &&
					jsonrpc.IsCode(err, jsonrpc.CodeMethodNotFound)) {
				// The engine will never take it; do not loop on it (persona.set
				// goes first, so an engine without it would hold up every turn;
				// an engine older than ADR 0010 I4 has no memory.edit or
				// history.forget and would hold up the removals after them).
				h.mu.Lock()
				h.dropHeadLocked(method, tid, fired)
				if method == "memory.export" {
					h.exportErr = "这个版本的引擎不能导出：" + err.Error()
					h.changedLocked()
				}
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
		if updateSeq != 0 {
			if len(h.projectUpdates) > 0 && h.projectUpdates[0].Seq == updateSeq {
				h.projectUpdates = h.projectUpdates[1:]
				h.projectUpdatesAck = updateSeq
			}
		} else if !command {
			if method == "memory.edit" {
				h.memoryEditedLocked(tid, res.Memory.ID)
			}
			if method == "plan.update" && !res.Applied {
				h.cardReturnRefusedLocked(tid, res.Reason)
			}
			dir := h.exportDirLocked(tid)
			h.dropHeadLocked(method, tid, fired)
			if method == "memory.export" {
				h.exportedLocked(dir, res.Export)
			}
		}
		h.handed++
		h.activity = h.cfg.Now()
		h.failures = 0
		h.mu.Unlock()
	}
}

func (h *Host) dropHeadLocked(method, tid string, f Fired) {
	switch method {
	case "source.deliver":
		if len(h.st.Backlog) > 0 && h.st.Backlog[0].ID == tid {
			h.orgStoredLocked(h.st.Backlog[0])
			h.st.Backlog = h.st.Backlog[1:]
		}
	case "schedule.fired":
		if len(h.st.Fired) > 0 && h.st.Fired[0] == f {
			h.st.Fired = h.st.Fired[1:]
		}
	case "persona.set":
		// A newer persona set meanwhile is still to be sent.
		if h.personaTextLocked() == tid {
			h.st.PersonaPending = false
		}
	case "rooms.changed":
		// A list set meanwhile (not the one sent) is still to be sent.
		if h.st.RoomsPending != nil && roomsKey(*h.st.RoomsPending) == tid {
			h.st.RoomsPending = nil
		}
	case "schedule.remove", "memory.forget", "memory.untidy", "todo.remove", "todo.done", "todo.add", "profile.set", "automation.accept", "tidy.run",
		"memory.edit", "history.forget", "history.personal", "memory.export":
		for i, r := range h.st.Removals {
			if removalTID(r) == tid {
				h.st.Removals = append(h.st.Removals[:i:i], h.st.Removals[i+1:]...)
				break
			}
		}
	case "task.update":
		if u := h.st.TaskEvents; len(u) > 0 && u[0].Event["id"] == tid {
			h.st.TaskEvents = u[1:]
		}
	case "action.settled":
		if c := h.st.Settled; len(c) > 0 && c[0].MessageID == tid {
			h.st.Settled = c[1:]
		}
	case "card.stop":
		if c := h.st.CardStops; len(c) > 0 && c[0].Card == tid {
			h.st.CardStops = c[1:]
		}
	case "code.start", "code.resume", "code.input", "code.stop":
		if c := h.st.CodeCalls; len(c) > 0 && c[0].ID == tid {
			h.st.CodeCalls = c[1:]
		}
	case "plan.update":
		for i, r := range h.st.CardReturns {
			if r.ID == tid {
				h.st.CardReturns = append(h.st.CardReturns[:i:i], h.st.CardReturns[i+1:]...)
				break
			}
		}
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
		} else if n.Reminder {
			h.mu.Lock()
			r := h.st.Reminders[n.ID]
			h.mu.Unlock()
			if r != nil {
				err = h.cfg.Post(ctx, reminderItem(n.ID, r))
			}
		} else {
			err = h.cfg.Post(ctx, Item{ID: n.ID, Text: n.Text, TS: n.TS})
		}
		if err == nil && n.LarkChat != "" {
			// Best effort: the card in the view is the reminder of record.
			if lerr := h.larkPush(ctx, n.LarkChat, n.Text); lerr != nil {
				h.logf("warn", "reminder %s not sent to Feishu: %v", n.ID, lerr)
			}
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

package host

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/yiyiSmallti/precinct-dovetail/sdk/alcove-plugin-go/jsonrpc"
)

// Replication of the organisation bot's workspace (daily-tools
// HOST-INTERFACE.md §4.3): the org bot runs in the cloud or on one of the
// member's devices, and its state follows whichever runs it through the
// organisation's change stream. Only the host with the org link replicates;
// the person's own bot never leaves the device.
//
// The engine pushes the row changes it makes (replica.push); the host hands
// them to cloister (org.replica.push), which stores them in the stream with
// this device's bot lease. When the engine starts it is replayed what it has
// not seen (org.replica.pull → replica.apply) and holds all work until the
// last page (done). Cloister asks for org.replica.flush before the bot moves
// to the cloud, so nothing made here is left behind.

// replicaPage is how many stream changes one org.replica.pull asks for.
const replicaPage = 500

// replicating reports whether the attached engine is told to replicate: on
// the org host, once cloister named this device's bot instance.
func (h *Host) replicatingLocked() bool {
	return h.cfg.OrgListener != nil && h.st.ReplicaOrigin != ""
}

// catchUpLocked reports whether the engine should start only to catch up
// and the link is up to pull: this device just became the org bot's primary,
// or the last engine stopped before it replayed the stream (Settle). That one
// may have changed things while it could not pull, and only after a replay
// does it push them; when the bot ran elsewhere meanwhile, the push is how
// they are put back to the stream's version (replica.push restore).
func (h *Host) catchUpLocked() bool { return (h.st.CatchUp || h.st.Settle) && h.org != nil }

// catchUp replays the stream past applied into e, page by page, and marks the
// last page done so the engine starts its work. Without the org link the
// engine runs on what it has, as an engine did before replication.
func (h *Host) catchUp(e *session, applied int64) {
	for h.ctx.Err() == nil {
		h.mu.Lock()
		o, gone := h.org, h.engine != e
		h.mu.Unlock()
		if gone {
			return
		}
		var page struct {
			Changes []json.RawMessage `json:"changes"`
		}
		if o != nil {
			ctx, cancel := context.WithTimeout(h.ctx, time.Minute)
			err := o.conn.Call(ctx, "org.replica.pull", map[string]int64{"after": applied, "limit": replicaPage}, &page)
			cancel()
			if err != nil {
				if !errors.Is(err, jsonrpc.ErrClosed) {
					h.logf("warn", "org.replica.pull: %v", err)
				}
				if !h.pause(2 * time.Second) {
					return
				}
				continue
			}
		} else {
			h.logf("warn", "the org link is not up: the org bot runs on what this device has")
		}
		done := len(page.Changes) < replicaPage
		params := map[string]any{"changes": page.Changes, "done": done}
		if page.Changes == nil {
			params["changes"] = []json.RawMessage{}
		}
		var res struct {
			Applied int64 `json:"applied"`
		}
		ctx, cancel := context.WithTimeout(h.ctx, 2*time.Minute)
		err := e.conn.Call(ctx, "replica.apply", params, &res)
		cancel()
		if err != nil {
			if jsonrpc.IsCode(err, jsonrpc.CodeMethodNotFound) || jsonrpc.IsCode(err, CodeUnsupported) {
				// An engine from before replication: it runs on what it has.
				h.logf("warn", "the daily engine does not replicate (%v)", err)
				h.caughtUp(e, o != nil)
				return
			}
			if errors.Is(err, jsonrpc.ErrClosed) {
				return
			}
			h.logf("warn", "replica.apply: %v", err)
			if !h.pause(2 * time.Second) {
				return
			}
			continue
		}
		applied = max(applied, res.Applied)
		if done {
			h.caughtUp(e, o != nil)
			return
		}
	}
}

// caughtUp ends the wait for a catch-up once the engine replayed the stream
// (pulled false: it could not, and the wait goes on).
func (h *Host) caughtUp(e *session, pulled bool) {
	h.mu.Lock()
	if pulled {
		e.replaying = false
	}
	if pulled && (h.st.CatchUp || h.st.Settle) {
		h.st.CatchUp, h.st.Settle = false, false
		h.saveLocked()
		h.logf("info", "the org bot caught up with the cloud")
	}
	h.mu.Unlock()
	h.poke()
}

func (h *Host) pause(d time.Duration) bool {
	select {
	case <-time.After(d):
		return true
	case <-h.ctx.Done():
		return false
	}
}

// replicaPush hands the engine's changes to cloister for the stream, and the
// engine what the stream refused back (restore).
func (h *Host) replicaPush(ctx context.Context, raw json.RawMessage) (any, error) {
	var q struct {
		Changes json.RawMessage `json:"changes"`
	}
	if err := json.Unmarshal(raw, &q); err != nil || len(q.Changes) == 0 {
		return nil, jsonrpc.Errorf(jsonrpc.CodeInvalidParams, "replica.push needs changes")
	}
	h.mu.Lock()
	o := h.org
	h.mu.Unlock()
	if o == nil {
		return nil, jsonrpc.Errorf(CodeRetryLater, "the org link is not connected")
	}
	var res struct {
		Restore json.RawMessage `json:"restore"`
	}
	if err := o.conn.Call(ctx, "org.replica.push", map[string]json.RawMessage{"changes": q.Changes}, &res); err != nil {
		return nil, jsonrpc.Errorf(CodeRetryLater, "org link: %v", err)
	}
	// What the stream did not take (made here while the bot ran elsewhere)
	// comes back with the stream's version, for the engine to put back.
	if len(res.Restore) > 0 && string(res.Restore) != "null" {
		return map[string]any{"ok": true, "restore": res.Restore}, nil
	}
	return map[string]bool{"ok": true}, nil
}

// replicaLog relays replica.log.push and replica.log.pull, the main Session's
// conversation log that follows the bot like its rows, to cloister as
// org.replica.log.push and org.replica.log.pull; cloister keeps the log in
// the organisation's sync service. A push the log did not take (it moved on
// while the bot ran elsewhere) is a result, {ok: false, length}, which the
// engine answers by stopping its pushes until it starts again and adopts the
// log. A cloister without the log refuses the method: the engine hears
// method not found and does without it.
func (h *Host) replicaLog(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	var q struct {
		Offset *int64          `json:"offset"`
		Events json.RawMessage `json:"events"`
		Limit  int             `json:"limit"`
	}
	if err := json.Unmarshal(raw, &q); err != nil || q.Offset == nil || *q.Offset < 0 || (method == "replica.log.push" && len(q.Events) == 0) {
		return nil, jsonrpc.Errorf(jsonrpc.CodeInvalidParams, "%s needs an offset (and events to push)", method)
	}
	h.mu.Lock()
	o := h.org
	h.mu.Unlock()
	if o == nil {
		return nil, jsonrpc.Errorf(CodeRetryLater, "the org link is not connected")
	}
	var params any = map[string]any{"offset": *q.Offset, "events": q.Events}
	if method == "replica.log.pull" {
		limit := q.Limit
		if limit <= 0 || limit > replicaPage {
			limit = replicaPage
		}
		params = map[string]any{"offset": *q.Offset, "limit": limit}
	}
	var res json.RawMessage
	if err := o.conn.Call(ctx, "org."+method, params, &res); err != nil {
		if jsonrpc.IsCode(err, jsonrpc.CodeMethodNotFound) {
			return nil, jsonrpc.Errorf(jsonrpc.CodeMethodNotFound, "org link: %v", err)
		}
		return nil, jsonrpc.Errorf(CodeRetryLater, "org link: %v", err)
	}
	return res, nil
}

// replicaFlush is org.replica.flush: the engine pushes what it has not and
// exits, so the bot can move to the cloud with all that happened here. While
// it is mid-turn it is asked again until ctx ends.
//
// A reminder this host fired without the engine (a one-shot notify does not
// start it) is not in the stream until the engine hears schedule.fired: the
// cloud would find it still due and send it again. So while one is unheard,
// the engine is started for it, replays, hears it, and only then is asked
// to exit.
func (h *Host) replicaFlush(ctx context.Context) (any, error) {
	h.mu.Lock()
	h.handingOver = true
	h.mu.Unlock()
	defer func() {
		h.mu.Lock()
		h.handingOver = false
		h.mu.Unlock()
	}()
	for {
		h.mu.Lock()
		e := h.engine
		unheard := h.replicatingLocked() && len(h.st.Fired) > 0
		wait := unheard || (e != nil && !e.closing && (!e.attached || e.replaying))
		h.mu.Unlock()
		if wait {
			h.poke()
			select {
			case <-ctx.Done():
				return nil, jsonrpc.Errorf(CodeRetryLater, "the org bot has not taken what it fired here yet")
			case <-time.After(250 * time.Millisecond):
			}
			continue
		}
		if e == nil || e.closing {
			return map[string]bool{"ok": true}, nil
		}
		var res struct {
			Quiescent    bool `json:"quiescent"`
			RetryAfterMs int  `json:"retryAfterMs"`
			PendingOut   int  `json:"pendingOutbox"`
		}
		err := e.conn.Call(ctx, "engine.idle", struct{}{}, &res)
		if errors.Is(err, jsonrpc.ErrClosed) {
			return map[string]bool{"ok": true}, nil
		}
		if err != nil {
			return nil, jsonrpc.Errorf(CodeRetryLater, "engine.idle: %v", err)
		}
		if res.Quiescent {
			h.mu.Lock()
			if h.engine == e {
				e.closing = true
				h.orgQuietLocked(res.PendingOut)
			}
			h.mu.Unlock()
			h.poke()
			return map[string]bool{"ok": true}, nil
		}
		select {
		case <-ctx.Done():
			return nil, jsonrpc.Errorf(CodeRetryLater, "the org bot is still busy")
		case <-time.After(time.Duration(max(res.RetryAfterMs, 500)) * time.Millisecond):
		}
	}
}

// orgPrimaryLocked records org.primary. Becoming primary starts the engine to
// catch up, and nothing fires until it has: the schedules this host holds are
// from before the cloud ran the bot.
func (h *Host) orgPrimaryLocked(active bool, origin string) {
	was := h.st.OrgPrimary
	if origin != "" {
		h.st.ReplicaOrigin = origin
	}
	if active && (was == nil || !*was) && h.replicatingLocked() {
		h.st.CatchUp = true
	}
	if !active {
		h.st.CatchUp = false
		h.projectUpdates, h.projectUpdatesAck = nil, 0
	}
	h.st.OrgPrimary = &active
	h.saveLocked()
}

// wipeOrgLocked removes the organisation's bot from this device after
// org.clear: the engine's workspace and everything this host kept for it,
// but the cleared items and what keeps a resend from being taken twice.
func (h *Host) wipeOrgLocked() {
	if h.cfg.OrgListener == nil {
		return
	}
	if e := h.engine; e != nil {
		e.nc.Close()
	}
	keep := newState()
	keep.OrgItems, keep.Inputs, keep.Ledger, keep.SoulMigrated = h.st.OrgItems, h.st.Inputs, h.st.Ledger, h.st.SoulMigrated
	h.st = keep
	h.projectUpdates, h.projectUpdatesAck = nil, 0
	entries, err := os.ReadDir(h.cfg.BotDir)
	if err != nil {
		h.logf("error", "clearing the org bot: %v", err)
	}
	for _, en := range entries {
		// SOUL.md is the default persona: the org bot's has nothing of the org.
		if n := en.Name(); n != StateFile && n != OrgLinkFile && n != "SOUL.md" {
			if err := os.RemoveAll(filepath.Join(h.cfg.BotDir, n)); err != nil {
				h.logf("error", "clearing the org bot: %v", err)
			}
		}
	}
	h.saveLocked()
}

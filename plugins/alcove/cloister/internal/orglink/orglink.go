// Package orglink is the cloister end of the org link (daily-org/1, Charter
// docs/protocols.md): a local connection to the daily sidecar over which
// cloister hands it the bot turns Cloister sends this device, and gets back
// the engine's output for them. What the person should see from the org
// goes the same way: daily shows it in the daily assistant's conversation
// and sends their clicks back.
//
// The daily sidecar listens and writes <Alcove data dir>/bot-org/org-link.json
// (0600, {endpoint, token}) each time it starts: bot-org is the workspace of
// the organisation's bot, apart from the person's own. Cloister dials, sends
// org.hello {protocol, token} first, then org.primary {active, origin} at
// once (origin: this device's bot instance, which tags the bot workspace
// changes made here).
// Framing is the daily-tools host interface's: one JSON-RPC 2.0 frame per
// line.
//
//	cloister → daily: org.hello, org.deliver {trigger, turn_id} → {accepted, duplicate},
//	                  org.primary {active}, org.fired {id, at},
//	                  org.notify {item} (an Alcove inbox item; the same id replaces it),
//	                  org.project.command (turn with a fenced stop/close request),
//	                  org.project.task_updates (cloud task events with their acknowledgement sequence),
//	                  org.clear {keep_prefix} (a wipe: every item shown goes but those ids,
//	                  and the org bot's workspace is emptied),
//	                  org.replica.flush (the engine pushes what it changed and exits:
//	                  the bot is about to leave this device)
//	daily → cloister: org.send {message, turn_id}, org.turn_done {turn_id},
//	                  org.action {id, action} (a button of a notified card),
//	                  org.project.task.* (launch, input, stop, updates/ack, resolve),
//	                  org.replica.push {changes} (engine row changes for the stream),
//	                  org.replica.pull {after, limit} → {changes, last_seq},
//	                  org.replica.log.push {offset, events} → {ok, length?} (the main
//	                  Session's events at the conversation log's offset; ok false when
//	                  the log is not that long: it moved on while the bot ran elsewhere),
//	                  org.replica.log.pull {offset, limit} → {events, length}
package orglink

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/yiyiSmallti/precinct-dovetail/plugins/alcove/cloister/internal/cloister"
	"github.com/yiyiSmallti/precinct-dovetail/sdk/alcove-plugin-go/jsonrpc"
)

// Protocol is the org link protocol this package speaks.
const Protocol = "daily-org/1"

// FileName is the rendezvous file under the bot workspace.
const FileName = "org-link.json"

// ErrNoLink is returned while no daily sidecar is connected.
var ErrNoLink = errors.New("org link: the daily sidecar is not connected")

// Handler serves what the daily sidecar sends.
type Handler interface {
	// Send is one engine message for Cloister (turnID empty when the
	// message answers no turn). Return only once it is safe with Cloister;
	// an error asks daily to send it again later.
	Send(ctx context.Context, message json.RawMessage, turnID string) error
	// TurnDone says the engine is quiescent after the turn's triggers.
	TurnDone(turnID string) error
	ProjectTask(ctx context.Context, operation string, params json.RawMessage) (json.RawMessage, error)
	// Action is a click on a button of a card sent with Notify.
	Action(ctx context.Context, id, action string) error
	// ReplicaPush stores the engine's bot workspace changes (daily-tools
	// ReplicaChange) in the change stream; an error asks daily to retry.
	// The changes the stream did not take come back as restore: each record
	// with its version in the stream, for the engine to put its copy back.
	ReplicaPush(ctx context.Context, changes []json.RawMessage) (restore []json.RawMessage, err error)
	// ReplicaPull reads the change stream after a position.
	ReplicaPull(ctx context.Context, after int64, limit int) (changes []json.RawMessage, lastSeq int64, err error)
	// ReplicaLogPush appends the main Session's events (daily-tools
	// LogEvent) to the bot's conversation log at offset. Not taken (ok
	// false) when the log's length is not offset, or the bot lease is
	// someone else's; length is the log's length then, when known. An
	// error asks daily to retry.
	ReplicaLogPush(ctx context.Context, offset int64, events []json.RawMessage) (ok bool, length int64, err error)
	// ReplicaLogPull reads the conversation log from offset, and its length.
	ReplicaLogPull(ctx context.Context, offset int64, limit int) (events []json.RawMessage, length int64, err error)
}

// Link keeps one connection to the daily sidecar while Run runs.
type Link struct {
	File    string // the rendezvous file
	Handler Handler
	// Primary is sent as org.primary right after the handshake, with
	// Origin, this device's bot instance ("" while unknown).
	Primary func() bool
	Origin  func() string
	Member  func() string
	// Connected runs (on its own goroutine) after each handshake.
	Connected func()
	Log       func(level, msg string)
	Poll      time.Duration // how often the rendezvous file is checked; default 2 s

	mu   sync.Mutex
	conn *jsonrpc.Conn
}

type rendezvous struct {
	Endpoint string `json:"endpoint"`
	Token    string `json:"token"`
}

func (l *Link) log(level, msg string) {
	if l.Log != nil {
		l.Log(level, msg)
	}
}

func (l *Link) poll() time.Duration {
	if l.Poll > 0 {
		return l.Poll
	}
	return 2 * time.Second
}

// Run connects whenever the rendezvous file names a live daily sidecar and
// reconnects when the file changes (daily restarted) or the link drops. It
// returns when ctx is done.
func (l *Link) Run(ctx context.Context) {
	var lastErr string
	for ctx.Err() == nil {
		b, err := os.ReadFile(l.File)
		if err == nil {
			err = l.session(ctx, b)
		} else if errors.Is(err, os.ErrNotExist) {
			err = nil // daily has not started yet, or the user has no daily bot
		}
		if err != nil && err.Error() != lastErr {
			l.log("warn", "org link: "+err.Error())
		}
		lastErr = ""
		if err != nil {
			lastErr = err.Error()
		}
		select {
		case <-ctx.Done():
		case <-time.After(l.poll()):
		}
	}
}

var errDropped = errors.New("connection to the daily sidecar closed")

// session runs one connection until it drops, the file changes or ctx ends.
func (l *Link) session(ctx context.Context, file []byte) error {
	var rv rendezvous
	if err := json.Unmarshal(file, &rv); err != nil || rv.Endpoint == "" {
		return errors.New("bad rendezvous file " + l.File)
	}
	dctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	nc, err := dial(dctx, rv.Endpoint)
	cancel()
	if err != nil {
		return err
	}
	defer nc.Close()
	sctx, stop := context.WithCancel(ctx)
	defer stop()
	conn := jsonrpc.New(nc, nc, l.handler())
	go conn.Serve(sctx)
	hctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	err = conn.Call(hctx, "org.hello", map[string]string{"protocol": Protocol, "token": rv.Token}, nil)
	if err == nil {
		active := true
		if l.Primary != nil {
			active = l.Primary()
		}
		err = conn.Call(hctx, "org.primary", l.primary(active), nil)
	}
	cancel()
	if err != nil {
		return err
	}
	l.mu.Lock()
	l.conn = conn
	l.mu.Unlock()
	defer func() {
		l.mu.Lock()
		if l.conn == conn {
			l.conn = nil
		}
		l.mu.Unlock()
	}()
	l.log("info", "org link: connected to the daily sidecar")
	if l.Connected != nil {
		go l.Connected()
	}
	t := time.NewTicker(l.poll())
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-conn.Done():
			return errDropped
		case <-t.C:
			if b, err := os.ReadFile(l.File); err == nil && !bytes.Equal(b, file) {
				return nil // daily restarted: reconnect with the new file
			}
		}
	}
}

func (l *Link) primary(active bool) map[string]any {
	p := map[string]any{"active": active}
	if l.Member != nil {
		if member := l.Member(); member != "" {
			p["member"] = member
		}
	}
	if l.Origin != nil {
		if o := l.Origin(); o != "" {
			p["origin"] = o
		}
	}
	return p
}

func (l *Link) handler() jsonrpc.Handler {
	type sendParams struct {
		Message json.RawMessage `json:"message"`
		TurnID  string          `json:"turn_id"`
	}
	type doneParams struct {
		TurnID string `json:"turn_id"`
	}
	return jsonrpc.HandlerFuncs{
		OnRequest: func(ctx context.Context, method string, raw json.RawMessage) (any, error) {
			switch method {
			case "org.send":
				var p sendParams
				if err := json.Unmarshal(raw, &p); err != nil || len(p.Message) == 0 {
					return nil, jsonrpc.Errorf(jsonrpc.CodeInvalidParams, "org.send needs message")
				}
				if err := l.Handler.Send(ctx, p.Message, p.TurnID); err != nil {
					return nil, jsonrpc.Errorf(-32020, "retry_later: %v", err)
				}
				return map[string]bool{"ok": true}, nil
			case "org.turn_done":
				var p doneParams
				json.Unmarshal(raw, &p)
				if p.TurnID != "" {
					if err := l.Handler.TurnDone(p.TurnID); err != nil {
						return nil, jsonrpc.Errorf(-32020, "retry_later: %v", err)
					}
				}
				return map[string]bool{"ok": true}, nil
			case "org.project.task.launch", "org.project.task.input", "org.project.task.stop", "org.project.task.updates/ack", "org.project.task.resolve", "org.project.task.issue-draft", "org.project.task.index-capability", "org.project.task.issue-create":
				result, err := l.Handler.ProjectTask(ctx, strings.TrimPrefix(method, "org.project.task."), raw)
				if err != nil {
					if status := cloister.Status(err); status == http.StatusBadRequest || status == http.StatusNotFound ||
						((method == "org.project.task.issue-draft" || method == "org.project.task.index-capability") && (status == http.StatusForbidden || status == http.StatusConflict)) {
						return nil, jsonrpc.Errorf(jsonrpc.CodeInvalidParams, "%v", err)
					}
					return nil, jsonrpc.Errorf(-32020, "retry_later: %v", err)
				}
				return result, nil
			case "org.action":
				var p struct {
					ID     string `json:"id"`
					Action string `json:"action"`
				}
				if err := json.Unmarshal(raw, &p); err != nil || p.ID == "" || p.Action == "" {
					return nil, jsonrpc.Errorf(jsonrpc.CodeInvalidParams, "org.action needs id and action")
				}
				if err := l.Handler.Action(ctx, p.ID, p.Action); err != nil {
					return nil, jsonrpc.Errorf(jsonrpc.CodeInternal, "%v", err)
				}
				return map[string]bool{"ok": true}, nil
			case "org.replica.push":
				var p struct {
					Changes []json.RawMessage `json:"changes"`
				}
				if err := json.Unmarshal(raw, &p); err != nil || len(p.Changes) == 0 {
					return nil, jsonrpc.Errorf(jsonrpc.CodeInvalidParams, "org.replica.push needs changes")
				}
				restore, err := l.Handler.ReplicaPush(ctx, p.Changes)
				if err != nil {
					return nil, jsonrpc.Errorf(-32020, "retry_later: %v", err)
				}
				if len(restore) > 0 {
					return map[string]any{"ok": true, "restore": restore}, nil
				}
				return map[string]bool{"ok": true}, nil
			case "org.replica.pull":
				var p struct {
					After int64 `json:"after"`
					Limit int   `json:"limit"`
				}
				if err := json.Unmarshal(raw, &p); err != nil || p.After < 0 {
					return nil, jsonrpc.Errorf(jsonrpc.CodeInvalidParams, "org.replica.pull needs after")
				}
				changes, last, err := l.Handler.ReplicaPull(ctx, p.After, min(max(p.Limit, 1), 1000))
				if err != nil {
					return nil, jsonrpc.Errorf(-32020, "retry_later: %v", err)
				}
				if changes == nil {
					changes = []json.RawMessage{}
				}
				return map[string]any{"changes": changes, "last_seq": last}, nil
			case "org.replica.log.push":
				var p struct {
					Offset *int64            `json:"offset"`
					Events []json.RawMessage `json:"events"`
				}
				if err := json.Unmarshal(raw, &p); err != nil || p.Offset == nil || *p.Offset < 0 || len(p.Events) == 0 {
					return nil, jsonrpc.Errorf(jsonrpc.CodeInvalidParams, "org.replica.log.push needs offset and events")
				}
				ok, length, err := l.Handler.ReplicaLogPush(ctx, *p.Offset, p.Events)
				if err != nil {
					return nil, jsonrpc.Errorf(-32020, "retry_later: %v", err)
				}
				if !ok {
					if length < 0 {
						return map[string]bool{"ok": false}, nil
					}
					return map[string]any{"ok": false, "length": length}, nil
				}
				return map[string]any{"ok": true, "length": length}, nil
			case "org.replica.log.pull":
				var p struct {
					Offset int64 `json:"offset"`
					Limit  int   `json:"limit"`
				}
				if err := json.Unmarshal(raw, &p); err != nil || p.Offset < 0 {
					return nil, jsonrpc.Errorf(jsonrpc.CodeInvalidParams, "org.replica.log.pull needs offset")
				}
				events, length, err := l.Handler.ReplicaLogPull(ctx, p.Offset, min(max(p.Limit, 1), 1000))
				if err != nil {
					return nil, jsonrpc.Errorf(-32020, "retry_later: %v", err)
				}
				if events == nil {
					events = []json.RawMessage{}
				}
				return map[string]any{"events": events, "length": length}, nil
			}
			return nil, jsonrpc.Errorf(jsonrpc.CodeMethodNotFound, "unknown method %s", method)
		},
		OnNotify: func(method string, raw json.RawMessage) {
			switch method {
			case "org.turn_done":
				var p doneParams
				json.Unmarshal(raw, &p)
				if p.TurnID != "" {
					if err := l.Handler.TurnDone(p.TurnID); err != nil {
						l.log("warn", "org link: org.turn_done notification: "+err.Error())
					}
				}
			case "org.send":
				// As a notification it cannot be retried; handle it off the
				// reading goroutine.
				var p sendParams
				if json.Unmarshal(raw, &p) == nil && len(p.Message) > 0 {
					go func() {
						if err := l.Handler.Send(context.Background(), p.Message, p.TurnID); err != nil {
							l.log("warn", "org link: org.send notification lost: "+err.Error())
						}
					}()
				}
			}
		},
	}
}

func (l *Link) current() *jsonrpc.Conn {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.conn
}

// IsConnected reports whether a daily sidecar is attached.
func (l *Link) IsConnected() bool { return l.current() != nil }

// Deliver hands daily one trigger of a turn.
func (l *Link) Deliver(ctx context.Context, trigger json.RawMessage, turnID string) (duplicate bool, err error) {
	c := l.current()
	if c == nil {
		return false, ErrNoLink
	}
	var out struct {
		Accepted  bool `json:"accepted"`
		Duplicate bool `json:"duplicate"`
	}
	if err := c.Call(ctx, "org.deliver", map[string]any{"trigger": trigger, "turn_id": turnID}, &out); err != nil {
		return false, err
	}
	if !out.Accepted && !out.Duplicate {
		return false, errors.New("org.deliver: not accepted")
	}
	return out.Duplicate, nil
}

// DeliverProjectCommand hands a project control turn to the org host.
func (l *Link) DeliverProjectCommand(ctx context.Context, command *cloister.ProjectCommand) error {
	c := l.current()
	if c == nil {
		return ErrNoLink
	}
	return c.Call(ctx, "org.project.command", command, nil)
}

func (l *Link) DeliverProjectTaskUpdates(ctx context.Context, updates []json.RawMessage) error {
	c := l.current()
	if c == nil {
		return ErrNoLink
	}
	return c.Call(ctx, "org.project.task_updates", updates, nil)
}

// DeliverProjectLocalEvents hands daily the task.update events of project
// tasks run on this device (ADR 0008); daily keeps them once per event id.
func (l *Link) DeliverProjectLocalEvents(ctx context.Context, events any) error {
	c := l.current()
	if c == nil {
		return ErrNoLink
	}
	return c.Call(ctx, "org.project.local_events", events, nil)
}

// SetPrimary tells daily whether this device holds the bot (org.primary).
func (l *Link) SetPrimary(ctx context.Context, active bool) error {
	c := l.current()
	if c == nil {
		return ErrNoLink
	}
	return c.Call(ctx, "org.primary", l.primary(active), nil)
}

// Flush has daily's org bot engine push the bot workspace changes it made
// and exit (org.replica.flush), before the bot moves elsewhere. Without a
// link there is no engine here to flush.
func (l *Link) Flush(ctx context.Context) error {
	c := l.current()
	if c == nil {
		return nil
	}
	err := c.Call(ctx, "org.replica.flush", struct{}{}, nil)
	if jsonrpc.IsCode(err, jsonrpc.CodeMethodNotFound) {
		return nil // a daily sidecar from before replication keeps the bot's state here
	}
	return err
}

// Fired tells daily that an occurrence (schedule id, RFC 3339 at) already
// fired elsewhere.
func (l *Link) Fired(ctx context.Context, id, at string) error {
	c := l.current()
	if c == nil {
		return ErrNoLink
	}
	return c.Call(ctx, "org.fired", map[string]string{"id": id, "at": at}, nil)
}

// Issue is the organisation Issue an org.notify item is about: its id and
// repository, either may be empty, and the step of it the item tells
// (alcove.IssueRef), when known.
type Issue struct {
	ID   string `json:"id,omitempty"`
	Repo string `json:"repo,omitempty"`
	Step string `json:"step,omitempty"`
}

// Notify hands daily an item to show in the daily assistant's conversation
// (an Alcove inbox item: kind message or card). It returns once daily
// stored it; the same id replaces what was shown. With issue, daily shows
// it where that Issue's notices go (a member's bot taking its repository);
// a daily that does not know the field shows it as any other.
func (l *Link) Notify(ctx context.Context, item any, issue *Issue) error {
	c := l.current()
	if c == nil {
		return ErrNoLink
	}
	params := map[string]any{"item": item}
	if issue != nil {
		params["issue"] = issue
	}
	return c.Call(ctx, "org.notify", params, nil)
}

// Clear has daily replace every org item it shows, except those whose id
// starts with keepPrefix, with a stub without org content (a wipe).
func (l *Link) Clear(ctx context.Context, keepPrefix string) error {
	c := l.current()
	if c == nil {
		return ErrNoLink
	}
	return c.Call(ctx, "org.clear", map[string]string{"keep_prefix": keepPrefix}, nil)
}

// Package alcoveplugin implements the sidecar side of Alcove host extension
// protocol v1 (Alcove SPEC 3.2; Charter docs/protocols.md). Alcove starts the
// sidecar with its working directory set to the executable's directory and
// talks newline-delimited JSON-RPC 2.0 over its stdin and stdout: Alcove
// sends hello, the sidecar answers ready, then either side may call the
// other. This package is written from the protocol document, not from
// Alcove's source.
package alcoveplugin

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"sync"
	"time"

	"github.com/yiyiSmallti/precinct-dovetail/sdk/alcove-plugin-go/jsonrpc"
)

// Protocol is the protocol major this package speaks.
const Protocol = 1

// Error codes Alcove answers sidecar calls with.
const (
	CodeNotGranted  = -32030 // capability or settings namespace not granted
	CodeUnavailable = -32031 // the host does not offer this service
)

// Hello is what Alcove sends first.
type Hello struct {
	Protocol      int      `json:"protocol"`
	AlcoveVersion string   `json:"alcoveVersion"`
	GrantedCaps   []string `json:"grantedCaps"`
	// DeviceID and DevicePublicKey are this Alcove's mesh identity (its
	// device id and base64 Ed25519 public key), what its other devices
	// authenticate it by; an older Alcove leaves them empty.
	DeviceID        string `json:"deviceId,omitempty"`
	DevicePublicKey string `json:"devicePublicKey,omitempty"`
}

// Has reports whether a capability was granted.
func (h Hello) Has(c string) bool {
	for _, g := range h.GrantedCaps {
		if g == c {
			return true
		}
	}
	return false
}

// Ready is the answer to hello. Name must equal the package name.
type Ready struct {
	Name            string            `json:"name"`
	Version         string            `json:"version"`
	UIContributions []json.RawMessage `json:"uiContributions"`
}

// LaunchContext is what launchHook receives before Alcove starts a runtime:
// a workspace's (WorkspaceID set), or one a plugin starts for one of its own
// profiles with runtime.ensure (Plugin set, WorkspaceID empty).
type LaunchContext struct {
	ModelLookup bool   `json:"modelLookup,omitempty"`
	WorkspaceID string `json:"workspaceId"`
	Plugin      string `json:"plugin,omitempty"`
	Profile     string `json:"profile"`
	Cwd         string `json:"cwd"`
}

// LaunchResult is a launch hook's answer. Alcove applies Env, and Provider
// from the plugin that owns the workspace (workspace.attach; needs the
// provider_endpoint capability). ProfilePatch is reserved.
type LaunchResult struct {
	Env          map[string]string `json:"env"`
	ProfilePatch []any             `json:"profilePatch"`
	// Provider, when set, is the model route the runtime starts with;
	// Alcove then injects no personal credential.
	Provider *LaunchProvider `json:"provider,omitempty"`
	// Claim, for a runtime another plugin starts (LaunchContext.Plugin), says
	// it runs on this plugin's route or not at all: with no Provider it is
	// not started, and Alcove keeps refusing while this plugin's hook cannot
	// be asked. A Provider implies it. An answer without either gives the
	// runtime back to the person's own credential.
	Claim bool `json:"claim,omitempty"`
}

// LaunchProvider selects a dsh provider route and model.
type LaunchProvider struct {
	Route string `json:"route"`
	Model string `json:"model"`
}

// Workspace is what sidecars see of a workspace.
type Workspace struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Dir     string `json:"dir"`
	Profile string `json:"profile"`
	// Owner is the plugin the workspace is attached to, if any.
	Owner string `json:"owner,omitempty"`
}

// WorkspaceEvent is onWorkspaceEvent's payload; Kind is opened, closed,
// created or removed.
type WorkspaceEvent struct {
	Kind      string    `json:"kind"`
	Workspace Workspace `json:"workspace"`
}

// UIAction is onUiAction's payload: a click on a card action or a settings
// button, or a settings form submit.
type UIAction struct {
	ContributionID string          `json:"contributionId"`
	Action         string          `json:"action"`
	Payload        json.RawMessage `json:"payload"`
}

// InboxInput is onInboxInput's payload: one thing the user typed in the
// general conversation view. Alcove resends it under the same ID until the
// sidecar answers, so handlers must be idempotent by ID and answer only once
// the input is stored.
type InboxInput struct {
	ID   string `json:"id"`
	Text string `json:"text"`
	TS   string `json:"ts"` // RFC 3339, UTC
	// Attachments are files the user attached to the input, by their path
	// on this machine. The plugin copies what it keeps: the originals may
	// move or go away.
	Attachments []Attachment `json:"attachments,omitempty"`
}

// Attachment is one file attached to an InboxInput.
type Attachment struct {
	Path string `json:"path"`
	Name string `json:"name"`
	Size int64  `json:"size"`
}

// SessionIdle identifies a workspace or plugin-owned runtime session.
// Text is the last turn's final answer; Error is
// set when the turn was cancelled or failed, or the runtime exited;
// Stopped says that the user stopped it (an older Alcove leaves it out).
type SessionIdle struct {
	RuntimeID   string `json:"runtimeId,omitempty"`
	WorkspaceID string `json:"workspaceId,omitempty"`
	SessionID   string `json:"sessionId"`
	Text        string `json:"text"`
	Error       string `json:"error,omitempty"`
	Stopped     bool   `json:"stopped,omitempty"`
}

// SessionWatcher is implemented by plugins that run sessions
// (workspace_session or background capability).
type SessionWatcher interface {
	OnSessionIdle(ev SessionIdle)
}

// SessionChanged is onSessionChanged (session_export capability, Charter
// ADR 0013): a conversation of a workspace the plugin owns grew to Seq.
// Reason is turn, compaction, end or approval.
type SessionChanged struct {
	WorkspaceID string `json:"workspaceId"`
	SessionID   string `json:"sessionId"`
	Seq         int    `json:"seq"`
	Reason      string `json:"reason"`
}

// SessionExporter is implemented by plugins holding session_export.
type SessionExporter interface {
	OnSessionChanged(ev SessionChanged)
}

// TaskHandover is onTaskHandover (workspace_task capability, Charter ADR
// 0011「在终端里接手」): the user took a task this plugin started into a
// terminal session of their own (State "terminal"), or gave it back
// ("returned"). While it is in the terminal, Alcove refuses the plugin's
// prompts to it.
type TaskHandover struct {
	WorkspaceID string `json:"workspaceId"`
	SessionID   string `json:"sessionId"`
	State       string `json:"state"`
	Terminal    string `json:"terminal,omitempty"`
}

// TaskHandoverWatcher is implemented by plugins that start tasks and want
// to know when the user takes one over in a terminal.
type TaskHandoverWatcher interface {
	OnTaskHandover(ev TaskHandover)
}

// CodeDelivery is onCodeDelivery (code_delivery capability, Charter ADR
// 0011 C5): Alcove asks the plugin that owns an organisation workspace to
// push a coding card's worktree to its Issue's generation branch (Op
// "publish"), to read that Issue's delivery (Op "status"), or to fetch the
// workspace repository's origin before a coding task starts from its
// default branch (Op "fetch", with the member's credential, which Alcove's
// own git does not have), or to review the Issue's pull request from the
// bot's conversation (Op "review": Action diff, merge or changes, Text the
// changes asked for). Worktree is the worktree's folder (for a fetch,
// the repository's root: the workspace's folder), Branch its local branch,
// Head the commit to push. A fetch carries no Project.
type CodeDelivery struct {
	Op          string `json:"op"`
	WorkspaceID string `json:"workspaceId"`
	Worktree    string `json:"worktree"`
	Branch      string `json:"branch"`
	Head        string `json:"head,omitempty"`
	Update      bool   `json:"update,omitempty"`
	Title       string `json:"title,omitempty"`
	Body        string `json:"body,omitempty"`
	// Action and Text are op review's: what the member does with the
	// Issue's pull request from the bot's conversation (diff, merge,
	// changes), and the changes asked for.
	Action  string              `json:"action,omitempty"`
	Text    string              `json:"text,omitempty"`
	Project CodeDeliveryProject `json:"project"`
}

// CodeDeliveryProject names the organisation Issue a coding card runs.
type CodeDeliveryProject struct {
	ProjectID  string `json:"projectId"`
	IssueID    string `json:"issueId"`
	Generation int    `json:"generation,omitempty"`
	Repo       string `json:"repo,omitempty"`
	TicketID   string `json:"ticketId,omitempty"`
	TaskID     string `json:"taskId,omitempty"`
}

// PublishResult answers a publish: OK with the pushed branch and where the
// member opens or finds the pull request, or Reason and Detail.
type PublishResult struct {
	OK           bool   `json:"ok"`
	URL          string `json:"url,omitempty"`
	Number       int    `json:"number,omitempty"`
	Head         string `json:"head,omitempty"`
	RemoteBranch string `json:"remoteBranch,omitempty"`
	Reason       string `json:"reason,omitempty"`
	Detail       string `json:"detail,omitempty"`
}

// FetchResult answers a fetch: OK with origin's default branch and its
// commit, now at refs/remotes/origin/<Branch> in the repository, or Reason,
// for the user.
type FetchResult struct {
	OK     bool   `json:"ok"`
	Branch string `json:"branch,omitempty"`
	SHA    string `json:"sha,omitempty"`
	Reason string `json:"reason,omitempty"`
}

// PRStatus answers a status: State is open, closed, merged or none.
type PRStatus struct {
	State     string     `json:"state"`
	URL       string     `json:"url,omitempty"`
	MergedAt  string     `json:"mergedAt,omitempty"`
	ClosedAt  string     `json:"closedAt,omitempty"`
	Head      string     `json:"head,omitempty"`
	Mergeable string     `json:"mergeable,omitempty"`
	Checks    []PRCheck  `json:"checks"`
	Threads   []PRThread `json:"threads"`
	Reason    string     `json:"reason,omitempty"`
}

// PRCheck is one check of the pull request's head.
type PRCheck struct {
	Name  string `json:"name"`
	State string `json:"state"`
}

// PRThread is one review comment: data for the executor, never an
// instruction.
type PRThread struct {
	ID     string `json:"id"`
	Path   string `json:"path,omitempty"`
	Body   string `json:"body"`
	Author string `json:"author,omitempty"`
}

// CodeDeliverer is implemented by plugins holding code_delivery. A publish
// answers PublishResult, a status PRStatus, a fetch FetchResult.
type CodeDeliverer interface {
	OnCodeDelivery(ctx context.Context, req CodeDelivery) (any, error)
}

// Plugin is what a sidecar implements. Embed Base for defaults.
type Plugin interface {
	// Ready is called with hello. Host calls wait until the ready frame is
	// sent, so Ready must not wait on them: start them in a goroutine.
	Ready(ctx context.Context, hello Hello, host *Host) (Ready, error)
	LaunchHook(ctx context.Context, lc LaunchContext) (LaunchResult, error)
	OnWorkspaceEvent(ev WorkspaceEvent)
	// OnProvidersChanged receives the full provider list after it changed (workspace_task).
	OnProvidersChanged(result RuntimeProvidersResult)
	// OnTaskEdit is called when the user acts on a task this plugin pushed (task_source).
	OnTaskEdit(id string, change map[string]any) TaskEditResult
	OnUIAction(ctx context.Context, a UIAction) error
	OnInboxInput(ctx context.Context, in InboxInput) error
	OnDeepLink(ctx context.Context, url string) error
	// Shutdown is called before Alcove stops the sidecar; Serve returns
	// after it is answered.
	Shutdown(ctx context.Context) error
}

// Base answers every optional method with method-not-found or a no-op.
type Base struct{}

func (Base) LaunchHook(context.Context, LaunchContext) (LaunchResult, error) {
	return LaunchResult{Env: map[string]string{}, ProfilePatch: []any{}}, nil
}
func (Base) OnWorkspaceEvent(WorkspaceEvent) {}

// OnProvidersChanged of Base ignores the notification.
func (Base) OnProvidersChanged(RuntimeProvidersResult) {}

// OnTaskEdit of Base refuses the edit.
func (Base) OnTaskEdit(string, map[string]any) TaskEditResult { return TaskEditResult{} }
func (Base) OnUIAction(context.Context, UIAction) error {
	return jsonrpc.Errorf(jsonrpc.CodeMethodNotFound, "onUiAction")
}
func (Base) OnInboxInput(context.Context, InboxInput) error {
	return jsonrpc.Errorf(jsonrpc.CodeMethodNotFound, "onInboxInput")
}
func (Base) OnDeepLink(context.Context, string) error {
	return jsonrpc.Errorf(jsonrpc.CodeMethodNotFound, "onDeepLink")
}
func (Base) Shutdown(context.Context) error { return nil }

// readyWait bounds how long a request waits for the handshake.
const readyWait = 10 * time.Second

// ErrNotReady is returned by handlers called before hello.
var ErrNotReady = errors.New("alcoveplugin: hello not received")

// Serve runs the protocol on stdin/stdout until Alcove closes stdin or
// shutdown is answered.
func Serve(ctx context.Context, p Plugin) error {
	return ServeStream(ctx, os.Stdin, os.Stdout, p)
}

// ServeStream is Serve over any stream pair (tests).
func ServeStream(ctx context.Context, r io.Reader, w io.Writer, p Plugin) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	s := &server{p: p, ready: make(chan struct{}), stop: cancel}
	s.host = &Host{s: s}
	s.conn = jsonrpc.New(r, w, s)
	errc := make(chan error, 1)
	go func() { errc <- s.conn.Serve(ctx) }()
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
		return nil
	}
}

type server struct {
	p     Plugin
	conn  *jsonrpc.Conn
	host  *Host
	stop  context.CancelFunc
	once  sync.Once
	ready chan struct{} // closed once ready was sent
	hello Hello

	// onBotsChanged snapshots, applied one at a time in the order they came
	// (a later full list must not be overtaken by an earlier one); only the
	// newest waiting one is kept.
	botsMu      sync.Mutex
	botsNext    []BotInfo
	botsWaiting bool
	botsRunning bool

	// onTaskHandover events, delivered one at a time in the order they came
	// (taken before given back), off the read loop.
	handMu      sync.Mutex
	handQueue   []TaskHandover
	handRunning bool
}

func decode[T any](raw json.RawMessage) (T, error) {
	var v T
	if len(raw) == 0 {
		return v, nil
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		return v, jsonrpc.Errorf(jsonrpc.CodeInvalidParams, "%v", err)
	}
	return v, nil
}

func (s *server) Request(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	if method == "hello" {
		h, err := decode[Hello](raw)
		if err != nil {
			return nil, err
		}
		if h.Protocol != Protocol {
			return nil, jsonrpc.Errorf(jsonrpc.CodeInvalidParams, "protocol %d not supported", h.Protocol)
		}
		s.hello = h
		r, err := s.p.Ready(ctx, h, s.host)
		if err != nil {
			return nil, err
		}
		if r.UIContributions == nil {
			r.UIContributions = []json.RawMessage{}
		}
		// Host calls made from Ready wait until the ready frame is out.
		return jsonrpc.Then{Result: r, After: func() { s.once.Do(func() { close(s.ready) }) }}, nil
	}
	// Alcove may send its next request as soon as it reads the ready frame,
	// which can be before this side marks the handshake done: wait for it.
	select {
	case <-s.ready:
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-time.After(readyWait):
		return nil, jsonrpc.Errorf(jsonrpc.CodeInternal, "%v", ErrNotReady)
	}
	switch method {
	case "launchHook":
		lc, err := decode[LaunchContext](raw)
		if err != nil {
			return nil, err
		}
		res, err := s.p.LaunchHook(ctx, lc)
		if res.Env == nil {
			res.Env = map[string]string{}
		}
		if res.ProfilePatch == nil {
			res.ProfilePatch = []any{}
		}
		return res, err
	case "onUiAction":
		a, err := decode[UIAction](raw)
		if err != nil {
			return nil, err
		}
		return struct{}{}, s.p.OnUIAction(ctx, a)
	case "onInboxInput":
		in, err := decode[InboxInput](raw)
		if err != nil {
			return nil, err
		}
		if in.ID == "" {
			return nil, jsonrpc.Errorf(jsonrpc.CodeInvalidParams, "onInboxInput needs id")
		}
		return struct{}{}, s.p.OnInboxInput(ctx, in)
	case "onDeepLink":
		q, err := decode[struct {
			URL string `json:"url"`
		}](raw)
		if err != nil {
			return nil, err
		}
		return struct{}{}, s.p.OnDeepLink(ctx, q.URL)
	case "onWorkspaceEvent":
		ev, err := decode[WorkspaceEvent](raw)
		if err != nil {
			return nil, err
		}
		s.p.OnWorkspaceEvent(ev)
		return struct{}{}, nil
	case "onTaskEdit":
		q, err := decode[struct {
			ID     string         `json:"id"`
			Change map[string]any `json:"change"`
		}](raw)
		if err != nil {
			return nil, err
		}
		return s.p.OnTaskEdit(q.ID, q.Change), nil
	case "onBotInput", "onCardAssigned", "onCardAnswer", "onCardStopped":
		b, ok := s.p.(BotsHandler)
		if !ok {
			break
		}
		return s.bots(ctx, b, method, raw)
	case "onCardCheck":
		c, ok := s.p.(CardCheckHandler)
		if !ok {
			break
		}
		q, err := decode[CardCheckNotice](raw)
		if err != nil {
			return nil, err
		}
		if q.Bot == "" || q.CardID == "" || q.Round < 1 {
			return nil, jsonrpc.Errorf(jsonrpc.CodeInvalidParams, "onCardCheck needs bot, cardId and round >= 1")
		}
		return struct{}{}, c.OnCardCheck(ctx, q)
	case "cloister.boardSession":
		handler, ok := s.p.(interface {
			BoardSession(context.Context, string, string) (string, error)
		})
		if !ok {
			break
		}
		q, err := decode[struct {
			Server string `json:"server"`
			Device string `json:"device"`
		}](raw)
		if err != nil {
			return nil, err
		}
		return handler.BoardSession(ctx, q.Server, q.Device)
	case "onCodeDelivery":
		d, ok := s.p.(CodeDeliverer)
		if !ok {
			break
		}
		req, err := decode[CodeDelivery](raw)
		if err != nil {
			return nil, err
		}
		if req.Op != "publish" && req.Op != "status" && req.Op != "fetch" && req.Op != "review" {
			return nil, jsonrpc.Errorf(jsonrpc.CodeInvalidParams, "onCodeDelivery op must be publish, status, fetch or review")
		}
		return d.OnCodeDelivery(ctx, req)
	case "mesh.message":
		m, ok := s.p.(MeshHandler)
		if !ok {
			break
		}
		req, err := decode[MeshMessage](raw)
		if err != nil {
			return nil, err
		}
		return m.OnMeshMessage(ctx, req)
	case "shutdown":
		err := s.p.Shutdown(ctx)
		return jsonrpc.Then{Result: struct{}{}, After: s.stop}, err
	}
	return nil, jsonrpc.Errorf(jsonrpc.CodeMethodNotFound, "unknown method %s", method)
}

func (s *server) Notify(method string, raw json.RawMessage) {
	if method == "onSessionIdle" {
		if w, ok := s.p.(SessionWatcher); ok {
			if ev, err := decode[SessionIdle](raw); err == nil {
				go w.OnSessionIdle(ev)
			}
		}
		return
	}
	if method == "onTaskHandover" {
		if w, ok := s.p.(TaskHandoverWatcher); ok {
			if ev, err := decode[TaskHandover](raw); err == nil {
				s.queueHandover(w, ev)
			}
		}
		return
	}
	if method == "onSessionChanged" {
		if w, ok := s.p.(SessionExporter); ok {
			if ev, err := decode[SessionChanged](raw); err == nil {
				go w.OnSessionChanged(ev)
			}
		}
		return
	}
	if method == "onWorkspaceEvent" {
		if ev, err := decode[WorkspaceEvent](raw); err == nil {
			go s.p.OnWorkspaceEvent(ev)
		}
		return
	}
	if method == "onBotsChanged" {
		if b, ok := s.p.(BotsHandler); ok {
			if q, err := decode[struct {
				Bots []BotInfo `json:"bots"`
			}](raw); err == nil {
				s.queueBots(b, q.Bots)
			}
		}
		return
	}
	if method == "onProvidersChanged" {
		if res, err := decode[RuntimeProvidersResult](raw); err == nil {
			go s.p.OnProvidersChanged(res)
		}
	}
}

// queueBots applies a bots snapshot off the read loop, after the ones before
// it; snapshots that came meanwhile collapse to the newest.
func (s *server) queueBots(b BotsHandler, list []BotInfo) {
	s.botsMu.Lock()
	s.botsNext, s.botsWaiting = list, true
	if s.botsRunning {
		s.botsMu.Unlock()
		return
	}
	s.botsRunning = true
	s.botsMu.Unlock()
	go func() {
		for {
			s.botsMu.Lock()
			if !s.botsWaiting {
				s.botsRunning = false
				s.botsMu.Unlock()
				return
			}
			next := s.botsNext
			s.botsNext, s.botsWaiting = nil, false
			s.botsMu.Unlock()
			b.OnBotsChanged(next)
		}
	}()
}

// queueHandover delivers a handover event off the read loop, after the
// ones before it: the watcher may wait on locks held by a handler that is
// itself waiting on this connection.
func (s *server) queueHandover(w TaskHandoverWatcher, ev TaskHandover) {
	s.handMu.Lock()
	s.handQueue = append(s.handQueue, ev)
	if s.handRunning {
		s.handMu.Unlock()
		return
	}
	s.handRunning = true
	s.handMu.Unlock()
	go func() {
		for {
			s.handMu.Lock()
			if len(s.handQueue) == 0 {
				s.handRunning = false
				s.handMu.Unlock()
				return
			}
			next := s.handQueue[0]
			s.handQueue = s.handQueue[1:]
			s.handMu.Unlock()
			w.OnTaskHandover(next)
		}
	}()
}

// bots answers the host's bots requests (BotsHandler).
func (s *server) bots(ctx context.Context, b BotsHandler, method string, raw json.RawMessage) (any, error) {
	switch method {
	case "onBotInput":
		in, err := decode[BotInput](raw)
		if err != nil {
			return nil, err
		}
		if in.Bot == "" || in.ID == "" {
			return nil, jsonrpc.Errorf(jsonrpc.CodeInvalidParams, "onBotInput needs bot and id")
		}
		return struct{}{}, b.OnBotInput(ctx, in)
	case "onCardAssigned":
		q, err := decode[struct {
			Card BoardCard `json:"card"`
		}](raw)
		if err != nil {
			return nil, err
		}
		if q.Card.ID == "" {
			return nil, jsonrpc.Errorf(jsonrpc.CodeInvalidParams, "onCardAssigned needs card.id")
		}
		return struct{}{}, b.OnCardAssigned(ctx, q.Card)
	case "onCardAnswer":
		a, err := decode[CardAnswer](raw)
		if err != nil {
			return nil, err
		}
		if a.CardID == "" || a.ID == "" {
			return nil, jsonrpc.Errorf(jsonrpc.CodeInvalidParams, "onCardAnswer needs cardId and id")
		}
		return struct{}{}, b.OnCardAnswer(ctx, a)
	default:
		q, err := decode[CardStopped](raw)
		if err != nil {
			return nil, err
		}
		if q.CardID == "" {
			return nil, jsonrpc.Errorf(jsonrpc.CodeInvalidParams, "onCardStopped needs cardId")
		}
		return struct{}{}, b.OnCardStopped(ctx, q)
	}
}

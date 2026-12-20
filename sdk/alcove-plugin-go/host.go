package alcoveplugin

import (
	"context"
	"encoding/json"
	"fmt"
)

// Host calls Alcove. Every call waits until the handshake finished.
type Host struct{ s *server }

func (h *Host) call(ctx context.Context, method string, params, out any) error {
	select {
	case <-h.s.ready:
	case <-ctx.Done():
		return ctx.Err()
	}
	return h.s.conn.Call(ctx, method, params, out)
}

// Hello returns what Alcove sent in hello.
func (h *Host) Hello() Hello { return h.s.hello }

// EnsureRuntime uses Alcove's default kind for a plugin-owned profile.
func (h *Host) EnsureRuntime(ctx context.Context, profile, cwd string, env map[string]string) (string, error) {
	out, err := h.EnsureRuntimeKind(ctx, profile, cwd, "", env)
	return out.RuntimeID, err
}

type RuntimeInfo struct {
	RuntimeID string `json:"runtimeId"`
	Kind      string `json:"kind"`
	Home      string `json:"home,omitempty"`
}

func (h *Host) EnsureRuntimeKind(ctx context.Context, profile, cwd, kind string, env map[string]string) (RuntimeInfo, error) {
	return h.EnsureRuntimeRoute(ctx, profile, cwd, kind, "", env)
}

// EnsureRuntimeRoute reuses the process only within the same route generation.
func (h *Host) EnsureRuntimeRoute(ctx context.Context, profile, cwd, kind, generation string, env map[string]string) (RuntimeInfo, error) {
	return h.EnsureRuntimeWith(ctx, RuntimeRequest{Profile: profile, Cwd: cwd, Kind: kind, Generation: generation, Env: env})
}

// RuntimeRequest is a runtime.ensure. Personal asks for the personal
// context (关于我) in the runtime; it needs personal_context, and a runtime
// an organisation holds never gets it (Charter ADR 0010).
type RuntimeRequest struct {
	Profile, Cwd, Kind, Generation string
	Env                            map[string]string
	Personal                       bool
}

// EnsureRuntimeWith is runtime.ensure with every option.
func (h *Host) EnsureRuntimeWith(ctx context.Context, r RuntimeRequest) (RuntimeInfo, error) {
	profile, cwd, kind, generation, env := r.Profile, r.Cwd, r.Kind, r.Generation, r.Env
	params := map[string]any{"profile": profile, "cwd": cwd}
	if r.Personal {
		params["personal"] = true
	}
	if generation != "" {
		params["routeGeneration"] = generation
	}
	if kind != "" {
		params["kind"] = kind
	}
	if env != nil {
		params["env"] = env
	}
	var out RuntimeInfo
	err := h.call(ctx, "runtime.ensure", params, &out)
	return out, err
}

type AgentProfile struct {
	SystemPrompt *string   `json:"systemPrompt,omitempty"`
	Tools        *[]string `json:"tools,omitempty"`
	Model        string    `json:"model,omitempty"`
	// Context rides beside the history at every step and is never logged
	// (the assistant's memories and today, ADR 0010 I4); Compaction is
	// the session's compaction strategy (ADR 0010 2.2). Both pass through
	// to the runtime as they are.
	Context    string          `json:"context,omitempty"`
	Compaction json.RawMessage `json:"compaction,omitempty"`
}

type RuntimePromptRequest struct {
	SessionID string        `json:"sessionId"`
	MessageID string        `json:"messageId,omitempty"`
	Text      string        `json:"text"`
	Mode      string        `json:"mode,omitempty"`
	Agent     *AgentProfile `json:"agent,omitempty"`
}

type RuntimePromptResult struct {
	MessageID string `json:"messageId"`
	Duplicate bool   `json:"duplicate"`
	Running   bool   `json:"running"`
}

func (h *Host) RuntimePrompt(ctx context.Context, runtimeID string, prompt RuntimePromptRequest) (RuntimePromptResult, error) {
	var out RuntimePromptResult
	params := struct {
		RuntimeID string `json:"runtimeId"`
		RuntimePromptRequest
	}{runtimeID, prompt}
	err := h.call(ctx, "session.prompt", params, &out)
	return out, err
}

func (h *Host) RuntimeCancel(ctx context.Context, runtimeID, sessionID string) (bool, error) {
	var out struct {
		Cancelled bool `json:"cancelled"`
	}
	err := h.call(ctx, "session.cancel", map[string]string{"runtimeId": runtimeID, "sessionId": sessionID}, &out)
	return out.Cancelled, err
}

// RegisterLaunchHook asks Alcove to call LaunchHook before each launch
// (runtime_launch_hook capability).
func (h *Host) RegisterLaunchHook(ctx context.Context) error {
	return h.call(ctx, "runtime.registerLaunchHook", struct{}{}, nil)
}

// RuntimeRegistration registers or updates a plugin-contributed runtime
// (runtime_provider capability).
type RuntimeRegistration struct {
	Kind    string   `json:"kind"`
	Title   string   `json:"title,omitempty"`
	Command string   `json:"command"`
	Args    []string `json:"args,omitempty"`
	// Mode is "managed" (default) or "native": a native runtime works as
	// itself on the user's own login and gets no SOUL, credential, route
	// or launch-hook variables (ADR 0008 决定 7).
	Mode string `json:"mode,omitempty"`
	// ReadOnly declares the runtime enforces read-only when launched with
	// ALCOVE_READ_ONLY=1, so the host may use it in a read-only org period.
	ReadOnly bool `json:"readOnly,omitempty"`
	// Permissions are the tiers besides workspace and read-only the runtime
	// keeps to under ALCOVE_PERMISSION (ADR 0018): "ask", "full".
	Permissions []string          `json:"permissions,omitempty"`
	Env         map[string]string `json:"env,omitempty"`
}

// RegisterRuntime registers or updates a runtime kind in Alcove
// (runtime_provider capability).
func (h *Host) RegisterRuntime(ctx context.Context, reg RuntimeRegistration) error {
	return h.call(ctx, "runtime.register", reg, nil)
}

// UnregisterRuntime unregisters a runtime kind (or all of this plugin's
// runtimes when kind is "") and stops running instances of that kind.
func (h *Host) UnregisterRuntime(ctx context.Context, kind string) error {
	return h.call(ctx, "runtime.unregister", map[string]string{"kind": kind}, nil)
}

// InboxItem is one entry in the general conversation view. Posting an ID
// again updates the entry. Set Text for a message or Card for a card.
type InboxItem struct {
	ID      string `json:"id"`
	Kind    string `json:"kind"` // "message" | "card"
	Text    string `json:"text,omitempty"`
	TS      string `json:"ts,omitempty"`
	ReplyTo string `json:"replyTo,omitempty"`
	Card    *Card  `json:"card,omitempty"`
	// Issue is the organisation's Issue the item is about, if any.
	Issue *IssueRef `json:"issue,omitempty"`
}

// IssueRef names the organisation's Issue an inbox item (PostInbox,
// PostBot) or a panel task (UpsertTask) is about. Several of them come at
// one step of an Issue, and Alcove notifies the person of it once. An
// Alcove from before it ignores it.
type IssueRef struct {
	ID    string `json:"id"`
	Title string `json:"title,omitempty"`
	// Step is the step an item tells (IssueReceived, IssueAccepted), empty
	// when the plugin cannot say.
	Step string `json:"step,omitempty"`
}

// Steps of an IssueRef.
const (
	IssueReceived = "received" // handed to the member: the receipt
	IssueAccepted = "accepted" // taken on, after the receipt said it came
)

// Card is declarative UI schema v1's card. A click on an action arrives as
// onUiAction with contributionId set to the inbox item's ID.
type Card struct {
	Title   string       `json:"title"`
	Body    string       `json:"body"`
	Actions []CardAction `json:"actions"`
}

// CardAction is one button; Style is "", "primary" or "danger".
type CardAction struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	Style string `json:"style,omitempty"`
}

// InboxPost shows or updates an item in the conversation view (inbox
// capability).
func (h *Host) InboxPost(ctx context.Context, item InboxItem) error {
	return h.call(ctx, "inbox.post", item, nil)
}

// UIRegister registers a declarative contribution (settings_page,
// sidebar_item or card); UIUpdate refreshes one the plugin registered.
func (h *Host) UIRegister(ctx context.Context, contribution any) error {
	return h.call(ctx, "ui.register", contribution, nil)
}

func (h *Host) UIUpdate(ctx context.Context, id string, data any) error {
	return h.call(ctx, "ui.update", map[string]any{"id": id, "data": data}, nil)
}

// SettingsRead reads a namespace the plugin owns (its package name or below)
// or "policy". A missing value comes back as null.
func (h *Host) SettingsRead(ctx context.Context, ns string) (json.RawMessage, error) {
	var out struct {
		Value json.RawMessage `json:"value"`
	}
	err := h.call(ctx, "settings.read", map[string]any{"ns": ns}, &out)
	return out.Value, err
}

func (h *Host) SettingsWrite(ctx context.Context, ns string, value any) error {
	return h.call(ctx, "settings.write", map[string]any{"ns": ns, "value": value}, nil)
}

// KeychainRef returns an opaque reference to a stored credential.
func (h *Host) KeychainRef(ctx context.Context, name string) (string, error) {
	var out struct {
		Ref string `json:"ref"`
	}
	err := h.call(ctx, "keychain.ref", map[string]any{"name": name}, &out)
	return out.Ref, err
}

// Log writes a line to the plugin's log in Alcove (sent as a notification,
// never blocks on an answer). Lines before the handshake are dropped.
func (h *Host) Log(level, msg string) {
	select {
	case <-h.s.ready:
		h.s.conn.Notify("log", map[string]string{"level": level, "msg": msg})
	default:
	}
}

// WorkspaceAttach makes the workspace this plugin's (workspace.attach,
// needs provider_endpoint): Alcove adds the plugin's package to the
// workspace profile and takes the plugin's launch-hook provider for it;
// a runtime already open for it is stopped.
func (h *Host) WorkspaceAttach(ctx context.Context, workspaceID string) error {
	return h.call(ctx, "workspace.attach", map[string]string{"workspaceId": workspaceID}, nil)
}

// WorkspaceDetach undoes WorkspaceAttach; unknown workspaces are a no-op.
func (h *Host) WorkspaceDetach(ctx context.Context, workspaceID string) error {
	return h.call(ctx, "workspace.detach", map[string]string{"workspaceId": workspaceID}, nil)
}

// LayerState is layers.state: whether sessions of the workspace run in
// session layers (Charter ADR 0015), why not when they would, and how many
// merges back wait for write permission.
type LayerState struct {
	Layers  bool   `json:"layers"`
	Reason  string `json:"reason"`
	Waiting int    `json:"waiting"`
}

// LayersState asks how the workspace's sessions run (layers.state, needs
// provider_endpoint and the workspace attached).
func (h *Host) LayersState(ctx context.Context, workspaceID string) (LayerState, error) {
	var out LayerState
	err := h.call(ctx, "layers.state", map[string]string{"workspaceId": workspaceID}, &out)
	return out, err
}

// LayersFlush merges back, in the order their turns ended, the session
// layers that waited for write permission (call it once this device holds
// the workspace's lease and has pulled). It returns how many merged.
func (h *Host) LayersFlush(ctx context.Context, workspaceID string) (int, error) {
	var out struct {
		Merged int `json:"merged"`
	}
	err := h.call(ctx, "layers.flush", map[string]string{"workspaceId": workspaceID}, &out)
	return out.Merged, err
}

// LayerSnapshot is layers.snapshot: a session's latest commit (Commit, on
// Branch) exported whole to Dir, which holds exactly its files until the
// next snapshot of the session or its removal.
type LayerSnapshot struct {
	Commit string `json:"commit"`
	Branch string `json:"branch"`
	Dir    string `json:"dir"`
}

// LayersSnapshot commits the session's layer and exports its latest commit
// (ADR 0015 决定 7: what a file Issue delivers). Needs provider_endpoint and
// the workspace attached to the plugin.
func (h *Host) LayersSnapshot(ctx context.Context, workspaceID, sessionID string) (LayerSnapshot, error) {
	var out LayerSnapshot
	err := h.call(ctx, "layers.snapshot", map[string]string{"workspaceId": workspaceID, "sessionId": sessionID}, &out)
	return out, err
}

// LayersPurge stops every session of an org workspace, forces its session
// layers' mounts off and deletes its LayerFS root and mount folder, unmerged
// changes included (ADR 0015 决定 8). Call it before deleting the folder.
func (h *Host) LayersPurge(ctx context.Context, workspaceID string) error {
	return h.call(ctx, "layers.purge", map[string]string{"workspaceId": workspaceID}, nil)
}

// SessionPrompt queues text on the plugin's own session (task-<id>) in a
// workspace it owns (workspace_session capability), starting the
// workspace's runtime on its owner route; OnSessionIdle follows once the
// session is idle. It returns the message id.
func (h *Host) SessionPrompt(ctx context.Context, workspaceID, sessionID, text string) (string, error) {
	var out struct {
		MessageID string `json:"messageId"`
	}
	err := h.call(ctx, "session.prompt", map[string]string{"workspaceId": workspaceID, "sessionId": sessionID, "text": text}, &out)
	return out.MessageID, err
}

// SessionCancel cancels the session's running turn and drops what is
// queued; false when it was not running.
func (h *Host) SessionCancel(ctx context.Context, workspaceID, sessionID string) (bool, error) {
	var out struct {
		Cancelled bool `json:"cancelled"`
	}
	err := h.call(ctx, "session.cancel", map[string]string{"workspaceId": workspaceID, "sessionId": sessionID}, &out)
	return out.Cancelled, err
}

// WorkspaceList returns Alcove's workspaces (workspace.list).
func (h *Host) WorkspaceList(ctx context.Context) ([]Workspace, error) {
	var out []Workspace
	err := h.call(ctx, "workspace.list", struct{}{}, &out)
	return out, err
}

// WorkspaceCreate makes folder dir (made when missing, under the user's
// home) a workspace and returns it; a folder that already is one returns
// that one (workspace.create, bots capability; Alcove 0.1.63 and later).
func (h *Host) WorkspaceCreate(ctx context.Context, name, dir string) (Workspace, error) {
	var out Workspace
	err := h.call(ctx, "workspace.create", map[string]string{"name": name, "dir": dir}, &out)
	return out, err
}

// InstalledPlugin is one entry of PluginsList.
type InstalledPlugin struct {
	Name       string `json:"name"`
	Version    string `json:"version"`
	Incomplete bool   `json:"incomplete,omitempty"`
}

// PluginsList returns the installed plugins (plugin_install capability).
func (h *Host) PluginsList(ctx context.Context) ([]InstalledPlugin, error) {
	var out []InstalledPlugin
	err := h.call(ctx, "plugins.list", struct{}{}, &out)
	return out, err
}

// TrustedKeys returns the signing keys Alcove trusts, base64
// (plugin_install capability).
func (h *Host) TrustedKeys(ctx context.Context) ([]string, error) {
	var out struct {
		Keys []string `json:"keys"`
	}
	err := h.call(ctx, "plugins.trustedKeys", struct{}{}, &out)
	return out.Keys, err
}

// InstallResult is how PluginsInstall ended; Installed is false when the
// user declined.
type InstallResult struct {
	Installed bool   `json:"installed"`
	Name      string `json:"name"`
	Version   string `json:"version"`
}

// PluginsInstall hands Alcove a downloaded package (path, with path+".sig"
// beside it) to install or to update the installed version with
// (plugin_install capability). Alcove checks the signature and the
// package, and asks the user; the call returns once they answered and the
// install finished, which can take minutes, so give it no short deadline.
func (h *Host) PluginsInstall(ctx context.Context, path string) (InstallResult, error) {
	var out InstallResult
	err := h.call(ctx, "plugins.install", map[string]string{"path": path}, &out)
	return out, err
}

// TaskRequest asks to run a task in one of the user's own workspaces:
// Prompt is the task session's first message, Title and Detail (markdown)
// what the user reads before deciding.
type TaskRequest struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	Prompt string `json:"prompt"`
	Detail string `json:"detail,omitempty"`
	Origin string `json:"origin,omitempty"`
	// Executor is the runtime kind the task must run on; "" picks by
	// origin defaults. An unregistered executor is refused, never
	// downgraded.
	Executor string `json:"executor,omitempty"`
	// Worktree is the name of the git worktree the task runs in.
	Worktree string `json:"worktree,omitempty"`
	// ReuseOf is the id of an earlier accepted task.start of this plugin:
	// its workspace is reused without asking the user again.
	ReuseOf string `json:"reuseOf,omitempty"`
	// LayerFrom is the id of an earlier accepted task.start of this plugin
	// in the same workspace: where Alcove runs the workspace's sessions in
	// session layers, the new task's layer goes on from that task's latest
	// commit with the folder as it is now brought in (ADR 0015 决定 7). A
	// conflict between them, or that layer gone, starts from the folder.
	LayerFrom string `json:"layerFrom,omitempty"`
	// Base is where a new worktree starts: "head" (default) or
	// "remote-default", origin's default branch after a fetch (ADR 0011).
	Base string `json:"base,omitempty"`
	// WorkspaceID is the caller's own attached workspace to run in: the
	// owner needs no confirmation. Others' workspaces go through the user.
	WorkspaceID string `json:"workspaceId,omitempty"`
	// Branch names the code Issue's branch (issue-…): the local branch is
	// alcove/<branch>.
	Branch     string `json:"branch,omitempty"`
	ReviewCard string `json:"reviewCard,omitempty"` // review routing only, never a workspace grant
	// CardID and Bot name the board card the task works on and the bot of
	// this plugin holding it (ADR 0012 B6): it runs in the card's workspace
	// without asking, on the device that workspace is on.
	CardID string `json:"cardId,omitempty"`
	Bot    string `json:"bot,omitempty"`
}

// TaskStart is the user's answer to a TaskRequest. An accepted task runs
// as the plugin's session SessionID in WorkspaceID.
type TaskStart struct {
	Accepted    bool   `json:"accepted"`
	WorkspaceID string `json:"workspaceId,omitempty"`
	SessionID   string `json:"sessionId,omitempty"`
	Reason      string `json:"reason,omitempty"`
	// WorktreePath and Branch are the task's git worktree and its local
	// branch, when it runs in one (ADR 0008).
	WorktreePath string `json:"worktreePath,omitempty"`
	Branch       string `json:"branch,omitempty"`
	// BaseSHA is the commit the worktree started from.
	BaseSHA string `json:"baseSha,omitempty"`
}

// TaskStart asks the user to run a task in a workspace of theirs, which
// they pick (workspace_task capability), and returns their answer: give
// it no short deadline. Once accepted, the session takes SessionPrompt and
// SessionCancel and reports OnSessionIdle like the plugin's own; asking
// again with the same ID returns the answer given.
func (h *Host) TaskStart(ctx context.Context, req TaskRequest) (TaskStart, error) {
	var out TaskStart
	err := h.call(ctx, "task.start", req, &out)
	return out, err
}

// WorktreeCall calls one of the coding tasks' worktree delivery methods
// (workspace_task capability, ADR 0011): worktree.commit, worktree.publish,
// worktree.restore or pr.status, passing params and the result through.
func (h *Host) WorktreeCall(ctx context.Context, method string, params json.RawMessage) (json.RawMessage, error) {
	switch method {
	case "worktree.commit", "worktree.publish", "worktree.restore", "pr.status":
	default:
		return nil, fmt.Errorf("%s is not a worktree delivery method", method)
	}
	var out json.RawMessage
	err := h.call(ctx, method, params, &out)
	return out, err
}

// Conversation is one task the user started in a personal workspace, as
// its view showed it (personal.history): the user's messages and the
// agent's answers, oldest first, the latest part of a long one (Cut).
type Conversation struct {
	WorkspaceID string `json:"workspaceId"`
	Workspace   string `json:"workspace"`
	TaskID      string `json:"taskId"`
	Title       string `json:"title,omitempty"`
	UpdatedAt   string `json:"updatedAt"`
	// Cursor asks for the conversations after this one (History's after),
	// for a reader that takes only part of a page; empty from an older
	// Alcove.
	Cursor   string           `json:"cursor,omitempty"`
	Messages []HistoryMessage `json:"messages"`
	Cut      bool             `json:"cut,omitempty"`
}

// HistoryMessage is one message of a Conversation; Role is user or
// assistant.
type HistoryMessage struct {
	Role string `json:"role"`
	Text string `json:"text"`
}

// History is a page of PersonalHistory: Next is the cursor for the
// following page, More whether there is one now.
type History struct {
	Conversations []Conversation `json:"conversations"`
	Next          string         `json:"next,omitempty"`
	More          bool           `json:"more"`
}

// PersonalHistory returns the conversations of the user's personal
// workspaces that moved after the cursor after (empty: all), oldest first,
// at most limit (0: the host's default) (personal_history capability).
// Org workspaces and tasks plugins ran are never in it.
func (h *Host) PersonalHistory(ctx context.Context, after string, limit int) (History, error) {
	var out History
	err := h.call(ctx, "personal.history", map[string]any{"after": after, "limit": limit}, &out)
	return out, err
}

// PersonalSkill is one skill of the personal context; Source is the
// plugin that wrote it.
type PersonalSkill struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Body        string `json:"body,omitempty"`
	Source      string `json:"source,omitempty"`
}

// PersonalContext is the profile and the skills (without bodies) every
// personal workspace reads, and the SOUL: Soul the user's, OrgSoul the one an
// organisation's agent uses (the default with the user's name only). An
// Alcove before ADR 0006 sends no SOUL; one before ADR 0010 no OrgSoul,
// Raw or Baseline.
type PersonalContext struct {
	Profile string          `json:"profile"`
	Soul    *PersonalSoul   `json:"soul,omitempty"`
	OrgSoul *PersonalSoul   `json:"orgSoul,omitempty"`
	Skills  []PersonalSkill `json:"skills"`
}

// PersonalSoul is a resolved SOUL.md: Text starts a prompt and Baseline
// follows it; Raw is the file as written, Custom whether the user rewrote
// the default.
type PersonalSoul struct {
	Name     string `json:"name"`
	Text     string `json:"text"`
	Custom   bool   `json:"custom"`
	Raw      string `json:"raw,omitempty"`
	Baseline string `json:"baseline,omitempty"`
}

// PersonalSetSoul replaces the user's SOUL.md; empty restores the default
// (personal_context capability).
func (h *Host) PersonalSetSoul(ctx context.Context, text string) error {
	return h.call(ctx, "personal.setSoul", map[string]string{"text": text}, nil)
}

// PersonalAppendSoulHabit adds one line to the SOUL's learned speaking
// habits (personal_context capability).
func (h *Host) PersonalAppendSoulHabit(ctx context.Context, line string) error {
	return h.call(ctx, "personal.appendSoulHabit", map[string]string{"line": line}, nil)
}

// PersonalGet reads the personal context (personal_context capability).
func (h *Host) PersonalGet(ctx context.Context) (PersonalContext, error) {
	var out PersonalContext
	err := h.call(ctx, "personal.get", struct{}{}, &out)
	return out, err
}

// PersonalSetProfile replaces the profile ("关于我", AGENTS.md) every
// personal workspace's agent reads; empty clears it (personal_context).
func (h *Host) PersonalSetProfile(ctx context.Context, text string) error {
	return h.call(ctx, "personal.setProfile", map[string]string{"text": text}, nil)
}

// PersonalPutSkill writes (or replaces) a skill every personal workspace
// can use (personal_context capability).
func (h *Host) PersonalPutSkill(ctx context.Context, s PersonalSkill) error {
	s.Source = ""
	return h.call(ctx, "personal.putSkill", map[string]any{"skill": s}, nil)
}

// PersonalRemoveSkill removes a skill of the personal context
// (personal_context capability).
func (h *Host) PersonalRemoveSkill(ctx context.Context, name string) error {
	return h.call(ctx, "personal.removeSkill", map[string]string{"name": name}, nil)
}

// RuntimeProviderInfo is one runtime the host can start for a task, as
// RuntimeProviders reports it.
type RuntimeProviderInfo struct {
	Kind     string `json:"kind"`
	Title    string `json:"title"`
	Mode     string `json:"mode,omitempty"`
	ReadOnly bool   `json:"readOnly,omitempty"`
	Ready    bool   `json:"ready"`
	Builtin  bool   `json:"builtin"`
}

// RuntimeProvidersResult is the runtime.providers answer (workspace_task).
type RuntimeProvidersResult struct {
	LocalEnabled bool                  `json:"localEnabled"`
	Providers    []RuntimeProviderInfo `json:"providers"`
}

// RuntimeProviders asks the host which runtimes a task may select and
// whether local execution is enabled (workspace_task capability).
func (h *Host) RuntimeProviders(ctx context.Context) (RuntimeProvidersResult, error) {
	var out RuntimeProvidersResult
	err := h.call(ctx, "runtime.providers", map[string]any{}, &out)
	return out, err
}

// PanelAction is a button on a panel task (at most 4).
type PanelAction struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	Style string `json:"style,omitempty"` // primary | danger
}

// PanelDeliverable is what a finished panel task produced.
type PanelDeliverable struct {
	Kind    string `json:"kind"` // diff | files | pr | revision | text
	Summary string `json:"summary"`
	URL     string `json:"url,omitempty"`
}

// PanelTask is one row of the task panel pushed with tasks.upsert
// (task_source capability).
type PanelTask struct {
	ID          string            `json:"id"`
	ParentID    string            `json:"parentId,omitempty"`
	Title       string            `json:"title"`
	State       string            `json:"state"` // proposed | planning | awaiting_start | queued | running | waiting | done | failed | cancelled
	Origin      string            `json:"origin"`
	WorkspaceID string            `json:"workspaceId,omitempty"`
	Worktree    string            `json:"worktree,omitempty"`
	Executor    string            `json:"executor,omitempty"`
	Order       int               `json:"order,omitempty"`
	Editable    bool              `json:"editable,omitempty"`
	Deliverable *PanelDeliverable `json:"deliverable,omitempty"`
	Actions     []PanelAction     `json:"actions,omitempty"`
	Detail      string            `json:"detail,omitempty"`
	// Attempts are the task's runs, oldest first, and Gates its questions
	// for the person (ADR 0016); the panel and remote devices show them.
	Attempts []PanelAttempt `json:"attempts,omitempty"`
	Gates    []PanelGate    `json:"gates,omitempty"`
	// Issue is the organisation's Issue the task is, if it is one.
	Issue *IssueRef `json:"issue,omitempty"`
}

// PanelAttempt is one run of a panel task (ADR 0016).
type PanelAttempt struct {
	ID          string `json:"id"`
	Attempt     int    `json:"attempt"`
	RetryOf     string `json:"retryOf,omitempty"`
	State       string `json:"state"` // pending | running | ended
	Executor    string `json:"executor,omitempty"`
	StartedAt   string `json:"startedAt,omitempty"`
	EndedAt     string `json:"endedAt,omitempty"`
	EndedReason string `json:"endedReason,omitempty"`
	Summary     string `json:"summary,omitempty"`
}

// PanelGate is a question that holds a panel task until the person answers
// it (ADR 0016); its options are the task's gate:<id>:<option> actions.
type PanelGate struct {
	ID         string   `json:"id"`
	Question   string   `json:"question"`
	Options    []string `json:"options,omitempty"`
	Attempt    int      `json:"attempt,omitempty"`
	State      string   `json:"state"` // open | answered | withdrawn
	Answer     string   `json:"answer,omitempty"`
	AnsweredBy string   `json:"answeredBy,omitempty"`
	AnsweredAt string   `json:"answeredAt,omitempty"`
}

// UpsertTask pushes or updates one row of the task panel (task_source).
func (h *Host) UpsertTask(ctx context.Context, t PanelTask) error {
	return h.call(ctx, "tasks.upsert", t, nil)
}

// RemoveTask withdraws one row of the task panel (task_source).
func (h *Host) RemoveTask(ctx context.Context, id string) error {
	return h.call(ctx, "tasks.remove", map[string]any{"id": id}, nil)
}

// TaskEditResult is what the plugin answers OnTaskEdit: accepted is
// whether the change was forwarded and applied.
type TaskEditResult struct {
	Accepted bool   `json:"accepted"`
	Reason   string `json:"reason,omitempty"`
}

// SessionInfo is one conversation sessions.list reports.
type SessionInfo struct {
	SessionID string `json:"sessionId"`
	TaskID    string `json:"taskId"`
	Seq       int    `json:"seq"`
	Status    string `json:"status"`
	UpdatedAt string `json:"updatedAt"`
}

// SessionRedaction is how Alcove masks a sessions.read page: Key is the
// organization's session key (base64), Kinds maps a rule kind to "mask" or
// "keep" (unlisted kinds are masked; SECRET always is).
type SessionRedaction struct {
	Key              string            `json:"key"`
	Kinds            map[string]string `json:"kinds,omitempty"`
	IncludeReasoning bool              `json:"includeReasoning,omitempty"`
}

// SessionPage is a sessions.read answer: the manifest, events with
// seq >= fromSeq (raw JSON, already masked on the device), the
// conversation's last seq and whether more follow.
type SessionPage struct {
	Manifest  map[string]any    `json:"manifest"`
	Events    []json.RawMessage `json:"events"`
	LastSeq   int               `json:"lastSeq"`
	More      bool              `json:"more"`
	Redaction struct {
		Version string         `json:"version"`
		Hits    map[string]int `json:"hits"`
	} `json:"redaction"`
}

// SessionsConfigure sets whether the conversations of an owned workspace
// go up, the line Alcove shows over its composer, and how many events wait
// (session_export).
func (h *Host) SessionsConfigure(ctx context.Context, workspaceID, upload, notice string, pending int) error {
	return h.call(ctx, "sessions.configure", map[string]any{"workspaceId": workspaceID, "upload": upload, "notice": notice, "pending": pending}, nil)
}

// SessionsList lists the conversations of an owned workspace with their
// latest seq (session_export); since ("" for all) is RFC 3339.
func (h *Host) SessionsList(ctx context.Context, workspaceID, since string) ([]SessionInfo, error) {
	var out struct {
		Sessions []SessionInfo `json:"sessions"`
	}
	q := map[string]any{"workspaceId": workspaceID}
	if since != "" {
		q["since"] = since
	}
	err := h.call(ctx, "sessions.list", q, &out)
	return out.Sessions, err
}

// SessionsRead reads a conversation from fromSeq, masked (session_export).
func (h *Host) SessionsRead(ctx context.Context, workspaceID, sessionID string, fromSeq, limit int, r SessionRedaction) (SessionPage, error) {
	var out SessionPage
	err := h.call(ctx, "sessions.read", map[string]any{"workspaceId": workspaceID, "sessionId": sessionID, "fromSeq": fromSeq, "limit": limit, "redaction": r}, &out)
	return out, err
}

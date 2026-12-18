// Package core is the cloister sidecar's logic, apart from the Alcove and
// org link plumbing: membership (join with WeCom, the org_token refresh,
// leaving and remote wipe), the policy snapshot Alcove enforces, the device
// event stream, this device's bot instance, and the bot turns Cloister
// sends this device while it is the bot's active environment.
//
// Membership and progress live in <Alcove data dir>/cloister/state.json
// (0600). That includes the refresh token: Alcove's keychain hands plugins
// opaque references only (keychain.resolveForRuntime is not offered yet),
// so the sidecar cannot read a secret back from it.
package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	alcove "github.com/yiyiSmallti/precinct-dovetail/sdk/alcove-plugin-go"

	"github.com/yiyiSmallti/precinct-dovetail/plugins/alcove/cloister/internal/cloister"
	"github.com/yiyiSmallti/precinct-dovetail/plugins/alcove/cloister/internal/orglink"
	"github.com/yiyiSmallti/precinct-dovetail/plugins/alcove/cloister/internal/sessup"
)

// Host is what core needs from Alcove (*alcoveplugin.Host has it).
type Host interface {
	UIUpdate(ctx context.Context, id string, data any) error
	SettingsWrite(ctx context.Context, ns string, value any) error
	WorkspaceList(ctx context.Context) ([]alcove.Workspace, error)
	WorkspaceAttach(ctx context.Context, workspaceID string) error
	WorkspaceDetach(ctx context.Context, workspaceID string) error
	SessionPrompt(ctx context.Context, workspaceID, sessionID, text string) (string, error)
	SessionCancel(ctx context.Context, workspaceID, sessionID string) (bool, error)
	TaskStart(ctx context.Context, req alcove.TaskRequest) (alcove.TaskStart, error)
	UpsertTask(ctx context.Context, t alcove.PanelTask) error
	RemoveTask(ctx context.Context, id string) error
	Log(level, msg string)
}

// Config is fixed for the sidecar's life.
type Config struct {
	DataDir  string // <Alcove data dir>/cloister
	LinkFile string // <Alcove data dir>/bot-org/org-link.json
	Version  string
	// Server is the Cloister address used until the user sets one
	// (PRECINCT_CLOISTER_URL). BotURL overrides where /v1/bot/* goes
	// (PRECINCT_CLOISTER_BOT_URL; tests with separate services).
	Server, BotURL string
	// SyncURL overrides where /v1/sync/* and /v1/leases/* go
	// (PRECINCT_CLOISTER_SYNC_URL; tests).
	SyncURL     string
	ProjectURL  string        // /v1/projects/*; "" uses the organization's service address
	LeaseRenew  time.Duration // workspace lease renewal and key expiry check; default 5 min
	PendingPoll time.Duration // refresh while the device awaits approval; default 15 s
	TurnTimeout time.Duration // close a turn daily never reported done; default 10 min
	LinkPoll    time.Duration // org link rendezvous check; default 2 s
	// RestartRetry is the pause before trying again to have Alcove stop a
	// runtime whose workspace lease moved, when the last try failed;
	// default 2 s.
	RestartRetry time.Duration
	// ExportRetry is the first pause between tries for a departure export
	// (it doubles, up to 30 min; default 5 s); ExportWindow is how long
	// Cloister may keep answering "no export" before the plugin stops
	// asking (default 72 h).
	ExportRetry, ExportWindow time.Duration
	// Reconnect is the first pause before the event stream is opened again,
	// which doubles while it keeps failing (default 1 s); LinkStartPoll is
	// how often a device outside an org checks whether the org link is
	// wanted yet (default 1 s); ProjectTaskPoll is the pause between fetches
	// of project task updates (default 2 s). Tests shorten them.
	Reconnect, LinkStartPoll, ProjectTaskPoll time.Duration
	HTTP                                      *http.Client // tests
	// Panel: the host granted task_source — local task offers land on the
	// task panel instead of the daily conversation (ADR 0008).
	Panel bool
	// OpenURL opens the sign-in page in the browser; nil leaves it to the
	// person (the settings page shows the link either way).
	OpenURL func(url string) error
	// SessionExport: the host granted session_export, so the conversations
	// of org workspaces go up to the session repository (sessions.go).
	// SessionPace, SessionProbe and SessionRetry are sessup's pauses
	// (defaults 10 s, 24 h, 30 s); tests shorten them.
	SessionExport                           bool
	SessionPace, SessionProbe, SessionRetry time.Duration
	// RenderOffice uses Quire's read-only renderer for the supplied local downloads.
	RenderOffice func(ctx context.Context, paths []string) ([]string, error)
	// MeshDeviceID and MeshPublicKey are Alcove's mesh identity (hello):
	// what the member claim is asked for (memberclaim.go). An older Alcove
	// says neither, and no claim is asked for.
	MeshDeviceID, MeshPublicKey string
	// Mesh: the host granted mesh, so the member's other paired devices
	// can join from the settings page (enroll.go).
	Mesh bool
	// ForgeRetry is the pause before asking again for the Gitea token
	// when Cloister is not ready (default 1 min).
	ForgeRetry time.Duration
	// ForgeIdleRetry is the pause before asking again when Cloister has no
	// Gitea yet, or waits for the member to bind their account (default
	// 30 min): Gitea may be turned on, or the account bound elsewhere.
	ForgeIdleRetry time.Duration
}

// StateFile is the state file's name in DataDir.
const StateFile = "state.json"

// SettingsID is the settings page contribution's id.
const SettingsID = "cloister"

// JoinItemID is the notice that the device was approved.
const JoinItemID = "join"

// State is what survives a restart.
type State struct {
	CloudSizes   map[string]CloudSize `json:"cloud_sizes,omitempty"`
	Server       string               `json:"server,omitempty"`
	DeviceName   string               `json:"device_name,omitempty"`
	OrgID        string               `json:"org_id,omitempty"`
	OrgUserID    string               `json:"org_user_id,omitempty"`
	DisplayName  string               `json:"display_name,omitempty"`
	Department   string               `json:"department,omitempty"`
	DeviceID     string               `json:"device_id,omitempty"`
	DeviceState  string               `json:"device_state,omitempty"` // "" = not in an org | pending | approved | signed_out
	RefreshToken string               `json:"refresh_token,omitempty"`
	// PolicyVersion is the snapshot last written to Alcove.
	PolicyVersion int    `json:"policy_version,omitempty"`
	LastEventID   string `json:"last_event_id,omitempty"`
	InstanceID    string `json:"instance_id,omitempty"`
	// BotActive is whether this device's bot instance was active when the
	// instances were last listed; BotLease is the bot lease's token while
	// this device holds it (botreplica.go).
	BotActive bool   `json:"bot_active,omitempty"`
	BotLease  string `json:"bot_lease,omitempty"`
	// BotNotTaken is what the change stream refused of the org bot's changes
	// made here while it ran elsewhere (this device was offline when the bot
	// was moved), shown on the settings page until this device runs the bot
	// again.
	BotNotTaken *NotTaken `json:"bot_not_taken,omitempty"`
	// Turns are bot turns this device was given and has not closed yet.
	Turns map[string]*Turn `json:"turns,omitempty"`
	// Closed remembers recently closed turns, so a replayed bot.turn is not
	// run twice.
	Closed []string `json:"closed,omitempty"`
	// Cards are outbox messages shown with buttons, by inbox item id.
	Cards map[string]Card `json:"cards,omitempty"`
	// Workspaces are the org workspaces on this device, by Alcove workspace
	// id; WorkspaceKey is the newest key from the grant (its not_after ends
	// the offline grace); Tasks are cloud tasks dispatched from here.
	Backups      map[string]*OrgWS      `json:"local_backups,omitempty"`
	Workspaces   map[string]*OrgWS      `json:"workspaces,omitempty"`
	WorkspaceKey *cloister.WorkspaceKey `json:"workspace_key,omitempty"`
	Tasks        map[string]*CloudTask  `json:"tasks,omitempty"`
	// Deleting holds org workspace folders a wipe still has to delete, by
	// Alcove workspace id; it survives the wipe and restarts, and only
	// what is listed here is ever deleted at startup.
	Deleting map[string]string `json:"deleting,omitempty"`
	// LocalTasks are the cloud bot's local task requests seen here, by
	// task id (localtasks.go).
	LocalTasks map[string]*LocalTask `json:"local_tasks,omitempty"`
	// Unlinked are cloud tasks dispatched for local task cards that no
	// card stands for any more; each is cancelled until Cloister confirms
	// (localtasks.go, cancelUnlinked).
	Unlinked []string `json:"unlinked,omitempty"`
	// Notices are items for the daily assistant's conversation that daily
	// has not taken yet (notify.go); a wipe drops those with org content.
	Notices   []Notice `json:"notices,omitempty"`
	NoticeSeq int64    `json:"notice_seq,omitempty"`
	// Exports are departure exports still to fetch (export.go). They are
	// the one thing about a membership a wipe keeps.
	Exports []PendingExport `json:"exports,omitempty"`
	// RepoWorkspaces are clones of project repositories attached here for
	// device-run code Issues, by Alcove workspace id; WantedRepos are the
	// repositories a launch found unmapped (offered on the settings page).
	// ProjectLocal are the device-run project tasks by the engine's task id,
	// ProjectEvents their events daily has not taken yet (projectlocal.go).
	RepoWorkspaces map[string]*RepoWS       `json:"repo_workspaces,omitempty"`
	WantedRepos    map[string]bool          `json:"wanted_repos,omitempty"`
	ProjectLocal   map[string]*ProjectLocal `json:"project_local,omitempty"`
	ProjectEvents  []ProjectLocalEvent      `json:"project_events,omitempty"`
	// FileWorkspaces are the folders file Issues of a project run in here,
	// by Alcove workspace id; WantedFiles the projects a launch found
	// without one (filelocal.go).
	FileWorkspaces map[string]*FileWS `json:"file_workspaces,omitempty"`
	WantedFiles    map[string]bool    `json:"wanted_files,omitempty"`
	// SessionsPolicy is the policy's sessions section (ADR 0013), kept
	// because the policy is fetched only when it changes.
	SessionsPolicy json.RawMessage `json:"sessions_policy,omitempty"`
	// PolicyETag is the ETag of the policy written to Alcove, sent back to
	// get a 304; a state saved before it was kept has none, so an upgrade
	// fetches the whole policy once. ClaimKeys are the policy snapshot's
	// member_claim_keys. Claim is this device's member claim, as written to
	// Alcove's policy/member (memberclaim.go).
	PolicyETag string       `json:"policy_etag,omitempty"`
	ClaimKeys  []string     `json:"member_claim_keys,omitempty"`
	Claim      *MemberClaim `json:"member_claim,omitempty"`
	// Forge is the member's Gitea token for this device (enroll.go).
	Forge *Forge `json:"forge,omitempty"`
	// PermissionMax is the policy's executors.permission.max (ADR 0018):
	// the loosest tier org work may run at; "" leaves Alcove's default.
	PermissionMax string `json:"permission_max,omitempty"`
	// PermissionSynced is set once a policy was read with the field above
	// kept: state saved before it fetches the whole policy once.
	PermissionSynced bool `json:"permission_synced,omitempty"`
}

// Card is an outbox message with actions, kept to settle a click.
type Card struct {
	MessageID string          `json:"message_id"`
	Actions   []messageAction `json:"actions"`
	At        time.Time       `json:"at"`
}

type messageAction struct {
	ID    string `json:"id"`
	Kind  string `json:"kind"`
	Label string `json:"label"`
	URL   string `json:"url,omitempty"`
}

// Core is one sidecar's state machine. Start it once.
type Core struct {
	cfg  Config
	h    Host
	link *orglink.Link
	// uiMu orders settings page updates (refreshUI); it is never held
	// together with mu by the same goroutine except in that order.
	uiMu sync.Mutex

	mu        sync.Mutex
	st        State
	token     string
	tokenExp  time.Time
	instances []cloister.Instance
	// switched says where the bot's main environment was just switched to
	// from the settings page, shown there as saved until the next switch.
	switched string
	// remotes is `git remote -v` of the personal workspace folders, by
	// folder, as the last page refresh read them while a repository waits
	// for its code workspace (readRemotes).
	remotes   map[string]string
	streaming bool
	// claimKeysStale: a member claim did not verify with the policy's
	// keys, so the next policy sync fetches the whole snapshot.
	claimKeysStale bool
	// claimErr is why this device has no member claim, shown on the
	// settings page until one comes (memberclaim.go).
	claimErr string
	// peers and peerViews are the member's other devices (enroll.go);
	// forgeMu keeps one Gitea token request at a time.
	peers     []alcove.MeshPeer
	peerViews map[string]*peerView
	forgeMu   sync.Mutex
	// forgeNeed is what the member has to do before this device gets a
	// Gitea credential, and forgeBind the binding the member started here
	// (enroll.go); nil when neither.
	forgeNeed *forgeNeed
	forgeBind *cloister.ForgeBinding
	// forgeIdle is the pending low-frequency retry (ForgeIdleRetry).
	forgeIdle *time.Timer
	// claimMu keeps one member claim request at a time (memberclaim.go).
	claimMu sync.Mutex
	// memberMu orders writing the policy and the member claim to Alcove
	// with clearing them when the membership ends (wipe), so one in flight
	// cannot be written back after they were cleared.
	memberMu sync.Mutex
	// policyMu keeps one policy fetch-and-write at a time (syncPolicy): a
	// slower fetch of an older snapshot, from the policy.updated handler or
	// a member claim's refetch, cannot overwrite a newer one written since.
	policyMu sync.Mutex
	netDown  bool // the event stream ended because Cloister could not be reached (see reachable)
	lastErr  string
	join     *joinFlow
	offer    *joinOffer                       // a join link waiting for the user to confirm it (ui.go)
	onCancel context.CancelFunc               // ends the current online session
	known    map[string]alcove.Workspace      // Alcove's workspaces
	cloudWS  []cloister.OrgWorkspace          // the user's org workspaces in Cloister
	gw       map[string]cloister.GatewayGrant // gateway tokens by cloud workspace id
	// grantUnsaved: the last join or refresh answer (its rotated refresh
	// token) could not be written to disk. Its org_token is not handed out
	// until it is, so a restart never finds only a refresh token Cloister
	// has already retired.
	grantUnsaved bool
	// dropDirs are the folders of an earlier membership a join found here
	// and that the new one does not take over; afterJoin deletes them.
	dropDirs []orgDir
	// launched is, by Alcove workspace id, what the runtime last started
	// there was told (see leaseSettled).
	launched map[string]launch
	// restarting holds the Alcove workspace ids whose runtime is being
	// restarted because the lease moved, a restart that failed and is being
	// retried included; the settings page does not call such a workspace
	// writable.
	restarting map[string]int

	project     projectView // under mu, so wipe can clear it immediately
	projectMu   sync.Mutex  // order board loads, selections and writes
	projectKick chan struct{}
	projectEvMu sync.Mutex // one hand-off of project local events at a time
	// projectIdle holds, by workspace|session, a turn end that came while its
	// project task's start was still being answered; projectPush cancels a
	// project task's push in flight. Both under mu.
	projectIdle map[string]alcove.SessionIdle
	// sess uploads org workspace conversations (nil without session_export).
	sess *sessup.Uploader
	// sessSig is the set of workspaces the uploader was last woken for.
	sessSig     string
	projectPush map[string]context.CancelFunc
	// flushOwed holds, by Alcove workspace id, the waiting session layers
	// whose merge (layers.flush) failed after this device got the lease;
	// the next push of the workspace merges them before it commits. Under mu.
	flushOwed map[string]bool

	tokMu    sync.Mutex // one refresh at a time
	pumpMu   sync.Mutex // one turn pump at a time
	localMu  sync.Mutex // one local task report flush at a time
	backupMu sync.Mutex
	syncMu   sync.Mutex // one workspace sync at a time
	noticeMu sync.Mutex // one notice flush at a time
	// syncCtx is cancelled (and replaced) by a wipe, stopping the syncs in
	// flight before the folders go.
	syncCtx    context.Context
	syncCancel context.CancelFunc
	kick       chan struct{}
	exportKick chan struct{} // a wipe left an export to fetch
	ctx        context.Context
	stop       context.CancelFunc
	wg         sync.WaitGroup
	// bgMu guards closed: once Close begins, spawn starts nothing more,
	// so wg.Wait covers every goroutine that may still write to DataDir.
	bgMu   sync.Mutex
	closed bool
}

var (
	errNotJoined = errors.New("还没有加入组织")
	errPending   = errors.New("等待组织管理员批准这台设备")
	errWiped     = errors.New("本机组织数据已清除")
)

// stateSignedOut is the device state after Cloister refused the refresh
// token without saying the device was revoked (rotated by a refresh whose
// answer was lost, say): the membership's login is gone, but the org
// folders stay until the person joins again (and picks them up), leaves, or
// the workspace key's offline grace runs out.
const stateSignedOut = "signed_out"

// inOrgLocked reports whether this device has a membership it can use or
// is waiting for; a signed-out one can join again. The caller holds mu.
func (c *Core) inOrgLocked() bool {
	return c.st.DeviceState != "" && c.st.DeviceState != stateSignedOut
}

// revokedNotice says why the org data left this device, from Cloister's
// refusal: an admin who rejected the pending device is told apart when the
// server says so (device_state), else it reads as a revocation.
func revokedNotice(err error) string {
	var e *cloister.Error
	if errors.As(err, &e) && e.DeviceState == "rejected" {
		return rejectedNotice
	}
	return revokedText
}

const (
	revokedText    = "本设备已被组织撤销，组织数据已从本机清除。"
	rejectedNotice = "组织管理员没有批准这台设备，本机的加入申请已清除。"
	signedOutText  = "本设备的组织登录已失效，请重新扫码加入；组织文件夹先保留在本机。"
)

// New loads the state; nothing runs until Start.
func New(cfg Config, h Host) (*Core, error) {
	if cfg.RestartRetry <= 0 {
		cfg.RestartRetry = 2 * time.Second
	}
	if cfg.PendingPoll <= 0 {
		cfg.PendingPoll = 15 * time.Second
	}
	if cfg.TurnTimeout <= 0 {
		cfg.TurnTimeout = 10 * time.Minute
	}
	if cfg.LeaseRenew <= 0 {
		cfg.LeaseRenew = 5 * time.Minute
	}
	if cfg.ExportRetry <= 0 {
		cfg.ExportRetry = 5 * time.Second
	}
	if cfg.ExportWindow <= 0 {
		cfg.ExportWindow = 72 * time.Hour
	}
	if cfg.Reconnect <= 0 {
		cfg.Reconnect = time.Second
	}
	if cfg.LinkStartPoll <= 0 {
		cfg.LinkStartPoll = time.Second
	}
	if cfg.ForgeRetry <= 0 {
		cfg.ForgeRetry = time.Minute
	}
	if cfg.ForgeIdleRetry <= 0 {
		cfg.ForgeIdleRetry = 30 * time.Minute
	}
	if cfg.ProjectTaskPoll <= 0 {
		cfg.ProjectTaskPoll = 2 * time.Second
	}
	if err := os.MkdirAll(cfg.DataDir, 0o700); err != nil {
		return nil, err
	}
	c := &Core{cfg: cfg, h: h, kick: make(chan struct{}, 1), exportKick: make(chan struct{}, 1)}
	c.syncCtx, c.syncCancel = context.WithCancel(context.Background())
	b, err := os.ReadFile(filepath.Join(cfg.DataDir, StateFile))
	switch {
	case err == nil:
		if err := json.Unmarshal(b, &c.st); err != nil {
			return nil, fmt.Errorf("%s: %w", StateFile, err)
		}
	case !errors.Is(err, os.ErrNotExist):
		return nil, err
	}
	if c.st.Server == "" {
		c.st.Server = cfg.Server
	}
	if c.st.DeviceName == "" {
		c.st.DeviceName, _ = os.Hostname()
	}
	c.interruptedLocalTasks()
	if err := c.startSessions(); err != nil {
		return nil, err
	}
	c.link = &orglink.Link{File: cfg.LinkFile, Handler: (*linkHandler)(c), Log: h.Log, Poll: cfg.LinkPoll,
		// The org bot's schedules fire where the bot runs: its workspace,
		// schedules included, follows it (botreplica.go).
		Primary:   c.botActive,
		Member:    func() string { c.mu.Lock(); defer c.mu.Unlock(); return c.st.OrgUserID },
		Origin:    func() string { c.mu.Lock(); defer c.mu.Unlock(); return c.st.InstanceID },
		Connected: func() { c.flushNotices(); c.pump() }}
	return c, nil
}

// Start runs the membership loop, the org link and the turn timer.
func (c *Core) Start() {
	c.ctx, c.stop = context.WithCancel(context.Background())
	c.projectKick = make(chan struct{}, 1)
	c.wg.Add(7)
	go func() { defer c.wg.Done(); c.runProjects(c.ctx) }()
	go func() { defer c.wg.Done(); c.runProjectTaskUpdates(c.ctx) }()
	c.resumeProjectLocal()
	go func() { defer c.wg.Done(); c.exportLoop(c.ctx) }()
	go func() { defer c.wg.Done(); c.keepLeases(c.ctx) }()
	go func() { defer c.wg.Done(); c.run(c.ctx) }()
	go func() {
		defer c.wg.Done()
		// The link matters inside an org, and for what a wipe still has to
		// tell the person once the membership is over (that the org data
		// is gone, where their export was saved): a sidecar that starts
		// outside an org with such a notice queued must deliver it too.
		// Start it once there is either.
		for !c.linkWanted() {
			select {
			case <-c.ctx.Done():
				return
			case <-time.After(c.cfg.LinkStartPoll):
			}
		}
		c.link.Run(c.ctx)
	}()
	go func() { defer c.wg.Done(); c.turnTimer(c.ctx) }()
	if c.sess != nil {
		c.wg.Add(1)
		go func() { defer c.wg.Done(); c.sess.Run(c.ctx) }()
	}
	c.spawn(func() {
		// Not c.ctx: a host call cancelled mid-write (by Close during
		// shutdown) makes the SDK close the stream to Alcove.
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		c.loadWorkspaces(ctx)
		c.refreshUI()
	})
}

// Close stops everything Start started and waits for the background work
// still in flight (pushes, flushes, saves), which writes into DataDir.
func (c *Core) Close() {
	c.bgMu.Lock()
	c.closed = true
	c.bgMu.Unlock()
	if c.stop != nil {
		c.stop()
	}
	c.wg.Wait()
	c.mu.Lock()
	j := c.join
	c.join = nil
	c.mu.Unlock()
	if j != nil {
		j.close()
	}
}

// spawn runs f in the background unless Close has begun; Close waits for it.
func (c *Core) spawn(f func()) {
	c.bgMu.Lock()
	defer c.bgMu.Unlock()
	if c.closed {
		return
	}
	c.wg.Add(1)
	go func() {
		defer c.wg.Done()
		f()
	}()
}

// life is cancelled by Close; long background work derives from it.
func (c *Core) life() context.Context {
	if c.ctx != nil {
		return c.ctx
	}
	return context.Background()
}

func (c *Core) client() *cloister.Client {
	c.mu.Lock()
	defer c.mu.Unlock()
	return &cloister.Client{AccessURL: c.st.Server, BotURL: c.cfg.BotURL, SyncURL: c.cfg.SyncURL, ProjectURL: c.cfg.ProjectURL,
		HTTP: c.cfg.HTTP, StreamHTTP: c.cfg.HTTP}
}

// linkWanted reports whether there is anything to say to the daily sidecar.
func (c *Core) linkWanted() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.st.DeviceState != "" || len(c.st.Notices) > 0
}

func (c *Core) joined() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.st.DeviceState != ""
}

// reachable notes that Cloister answered a call: an event stream that ended
// because it could not be reached reconnects now rather than after its
// backoff, so what was sent meanwhile shows without that delay.
func (c *Core) reachable() {
	c.mu.Lock()
	down := c.netDown && !c.streaming
	c.netDown = false
	c.mu.Unlock()
	if down {
		c.wake()
	}
}

func (c *Core) wake() {
	select {
	case c.kick <- struct{}{}:
	default:
	}
}

// save writes the state; the caller holds mu.
func (c *Core) save() error {
	c.sessKickLocked()
	b, err := json.MarshalIndent(c.st, "", "  ")
	if err != nil {
		return err
	}
	p := filepath.Join(c.cfg.DataDir, StateFile)
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

func (c *Core) logf(level, format string, a ...any) { c.h.Log(level, fmt.Sprintf(format, a...)) }

func platform() string {
	switch runtime.GOOS {
	case "darwin":
		return "macos"
	case "windows":
		return "windows"
	}
	return "linux"
}

// ---------- membership ----------

// authToken returns a usable org_token, refreshing it when it is missing or
// about to expire.
func (c *Core) authToken(ctx context.Context) (string, error) {
	c.tokMu.Lock()
	defer c.tokMu.Unlock()
	c.mu.Lock()
	if c.grantUnsaved {
		// Persist before use: the refresh token in memory is the only one
		// Cloister still takes.
		if err := c.save(); err != nil {
			c.mu.Unlock()
			return "", err
		}
		c.grantUnsaved = false
	}
	tok, exp, refresh, state := c.token, c.tokenExp, c.st.RefreshToken, c.st.DeviceState
	c.mu.Unlock()
	if state == "" || refresh == "" {
		return "", errNotJoined
	}
	if tok != "" && time.Until(exp) > time.Minute {
		return tok, nil
	}
	g, err := c.client().Refresh(ctx, refresh)
	switch {
	case cloister.Code(err) == "revoked":
		c.wipe(revokedNotice(err))
		return "", errWiped
	case cloister.Code(err) == "device_pending":
		c.mu.Lock()
		changed := c.st.DeviceState != "pending"
		c.st.DeviceState = "pending"
		c.project = projectView{}
		c.save()
		c.mu.Unlock()
		if changed {
			c.publishProjectPage()
		}
		return "", errPending
	case cloister.Status(err) == http.StatusUnauthorized:
		// The refresh token is no longer valid, and Cloister did not say the
		// device was revoked: maybe it was rotated by a refresh whose answer
		// was lost. Only the login goes; the folders, and the edits in them
		// not synced yet, stay for joining again (signOut).
		c.logf("warn", "the organization refused the refresh token: %v", err)
		c.signOut()
		return "", errNotJoined
	case err != nil:
		return "", err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.st.RefreshToken != refresh {
		return "", errWiped // wiped or left meanwhile
	}
	was := c.st.DeviceState
	c.applyGrant(g)
	if err := c.save(); err != nil {
		c.grantUnsaved = true
		return "", err
	}
	if was == "pending" && c.st.DeviceState == "approved" {
		// Approval may take a while: the person hears of it through the
		// daily assistant.
		text := fmt.Sprintf("已加入组织，本设备「%s」已获组织管理员批准。", c.st.DeviceName)
		c.spawn(func() {
			c.post(alcove.InboxItem{ID: JoinItemID, Kind: "message", Text: text})
			c.refreshUI()
			c.publishProjectPage()
		})
	}
	if c.token == "" {
		return "", errPending
	}
	return c.token, nil
}

// applyGrant stores a join or refresh answer; the caller holds mu.
func (c *Core) applyGrant(g cloister.Grant) {
	c.st.OrgID, c.st.OrgUserID, c.st.DeviceID = g.OrgID, g.OrgUserID, g.DeviceID
	if g.DisplayName != "" {
		c.st.DisplayName = g.DisplayName
	}
	if g.Department != "" {
		c.st.Department = g.Department
	}
	c.st.DeviceState = g.DeviceState
	if c.st.DeviceState == "" {
		c.st.DeviceState = "pending"
	}
	c.st.RefreshToken = g.RefreshToken
	for _, k := range g.WorkspaceKeys {
		if c.st.WorkspaceKey == nil || k.KeyVersion >= c.st.WorkspaceKey.KeyVersion {
			k := k
			c.st.WorkspaceKey = &k
		}
	}
	c.token, c.tokenExp = g.OrgToken, g.ExpiresAt
	if c.token != "" && c.tokenExp.IsZero() {
		c.tokenExp = time.Now().Add(10 * time.Minute)
	}
}

// call runs fn with an org_token, retrying once with a fresh token when
// Cloister answers 401.
func (c *Core) call(ctx context.Context, fn func(token string) error) error {
	for try := 0; ; try++ {
		tok, err := c.authToken(ctx)
		if err != nil {
			return err
		}
		err = fn(tok)
		if err == nil || cloister.Status(err) != 0 {
			c.reachable()
		}
		if cloister.Code(err) == "revoked" {
			c.wipe(revokedNotice(err))
			return errWiped
		}
		if cloister.Status(err) != http.StatusUnauthorized || try > 0 {
			return err
		}
		c.mu.Lock()
		if c.token == tok {
			c.token = ""
		}
		c.mu.Unlock()
	}
}

// run keeps the device online while it is in an org.
func (c *Core) run(ctx context.Context) {
	backoff := c.cfg.Reconnect
	for ctx.Err() == nil {
		var wait time.Duration // 0: until kicked
		_, err := c.authToken(ctx)
		switch {
		case errors.Is(err, errNotJoined), errors.Is(err, errWiped):
		case errors.Is(err, errPending):
			wait = c.cfg.PendingPoll
		case err != nil:
			c.logf("warn", "connecting to the organization: %v", err)
			c.setErr(orgErrText(err))
			wait, backoff = backoff, min(backoff*2, time.Minute)
		default:
			c.mu.Lock()
			c.netDown = false
			c.mu.Unlock()
			err = c.online(ctx)
			if ctx.Err() != nil {
				return
			}
			if err != nil && !errors.Is(err, errWiped) && !errors.Is(err, errNotJoined) && !errors.Is(err, errPending) {
				c.logf("warn", "event stream ended: %v", err)
				c.setErr(streamErrText(err))
			}
			if err != nil {
				wait, backoff = backoff, min(backoff*2, 30*time.Second)
				// Cloister unreachable (no HTTP answer): the backoff grows
				// while it stays so, and the device may be back long before
				// the next try. Another call that gets an answer cuts it short.
				c.mu.Lock()
				c.netDown = cloister.Status(err) == 0
				c.mu.Unlock()
			} else {
				wait, backoff = c.cfg.Reconnect, c.cfg.Reconnect
			}
		}
		c.refreshUI()
		var timer <-chan time.Time
		if wait > 0 {
			timer = time.After(wait)
		}
		select {
		case <-ctx.Done():
		case <-c.kick:
		case <-timer:
		}
	}
}

func (c *Core) setErr(s string) {
	c.mu.Lock()
	c.lastErr = s
	c.mu.Unlock()
}

// online syncs the policy and bot instance, then follows the event stream
// until it ends.
func (c *Core) online(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	c.mu.Lock()
	c.onCancel = cancel
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		c.streaming = false
		c.onCancel = nil
		c.mu.Unlock()
	}()
	if err := c.syncPolicy(ctx); err != nil {
		return err
	}
	if err := c.syncInstances(ctx); err != nil {
		c.logf("warn", "bot instances: %v", err)
	}
	c.spawn(func() { c.syncClaim(ctx) })
	c.spawn(func() { c.syncForge(ctx, false); c.refreshPeers(ctx) })
	c.spawn(func() { c.pump() })
	c.spawn(func() {
		c.syncCloudList(ctx)
		c.flushLocalUpdates(ctx)
		c.cancelUnlinked(ctx)
		c.catchUpTasks(ctx)
		c.renewAll(ctx)
	})
	return c.call(ctx, func(tok string) error {
		c.mu.Lock()
		last := c.st.LastEventID
		c.mu.Unlock()
		return c.client().Stream(ctx, tok, last, func() {
			c.mu.Lock()
			c.streaming, c.lastErr = true, ""
			c.mu.Unlock()
			c.wakeProjects()
			c.refreshUI()
		}, func(ev cloister.Event) error { return c.event(ctx, ev) })
	})
}

// event handles one stream event, then records it as seen.
func (c *Core) event(ctx context.Context, ev cloister.Event) error {
	switch ev.Type {
	case "policy.updated":
		if err := c.syncPolicy(ctx); err != nil {
			return err // reconnect resumes before this event
		}
		// The organisation may have turned Gitea on with it.
		c.spawn(func() { c.syncForge(ctx, false) })
	case "forge.updated":
		// An account was made or bound for the member, or they have to
		// choose (API 1.16.0): ask again whatever this device holds.
		c.spawn(func() { c.syncForge(ctx, true) })
	case "wipe":
		c.wipe("组织要求清除本机组织数据，已清除。")
		return errWiped
	case "device.state":
		switch ev.DeviceState {
		case "rejected":
			c.wipe(rejectedNotice)
			return errWiped
		case "revoked":
			c.wipe(revokedText)
			return errWiped
		}
	case "bot.instance":
		if err := c.syncInstances(ctx); err != nil {
			c.logf("warn", "bot instances: %v", err)
		}
	case "bot.handover":
		if ev.Handover != nil {
			c.spawn(func() { c.botHandover(*ev.Handover) })
		}
	case "bot.turn":
		if ev.Turn != nil {
			turn := &Turn{ID: ev.Turn.TurnID, Triggers: ev.Turn.Triggers}
			if err := c.storeTurn(turn, ev.ID); err != nil {
				return fmt.Errorf("saving turn %s: %w", turn.ID, err)
			}
			c.spawn(func() { c.pump() })
			return nil // storeTurn saved the event id with the turn
		}
	case "bot.project.command":
		if command := ev.ProjectCommand; command != nil && command.TurnID != "" && command.EventID != "" &&
			(command.Method == "thread.stop" || command.Method == "thread.closed") {
			if err := c.storeTurn(&Turn{ID: command.TurnID, Command: command}, ev.ID); err != nil {
				return err
			}
			c.spawn(func() { c.pump() })
			return nil
		}
	case "project.changed":
		c.wakeProjects()
	case "lease.changed":
		if ev.Lease != nil {
			c.leaseChanged(ev.Lease)
		}
	case "task.event":
		if ev.TaskEvent != nil {
			c.taskEvent(ctx, ev.TaskEvent)
		}
	case "local_task":
		if ev.LocalTask != nil {
			c.localTask(ctx, ev.LocalTask)
		}
	case "outbox.message":
		if len(ev.Message) > 0 {
			if err := c.showMessage(ctx, ev.Message); err != nil {
				return err
			}
		}
	}
	if ev.ID != "" {
		c.mu.Lock()
		c.st.LastEventID = ev.ID
		c.save()
		c.mu.Unlock()
	}
	return nil
}

// maxPolicy is the most Alcove keeps in one settings namespace (its
// sidecar.MaxSettingsSize): a larger policy is refused whole.
const maxPolicy = 1 << 20

// fitPolicy keeps the policy within what Alcove takes. The bots the
// organisation distributes (alcove_bots.bots, ADR 0012 design 8) are the
// only part that can grow that far: when the policy would not fit, they are
// left out and alcove_bots.bots_error says why, so every other rule still
// applies and the bots already on the device stay.
func fitPolicy(value map[string]any) {
	raw, err := json.Marshal(value)
	if err != nil || len(raw) <= maxPolicy {
		return
	}
	ab, ok := value["alcove_bots"].(map[string]any)
	if !ok {
		return
	}
	n := 0
	if list, ok := ab["bots"].([]any); ok {
		n = len(list)
	}
	delete(ab, "bots")
	ab["bots_error"] = fmt.Sprintf("组织下发的 %d 个 bot 连同策略共 %d 字节，超过 Alcove 策略的上限 %d 字节，这次没有下发；请组织管理员缩小 bot 包或减少下发的个数", n, len(raw), maxPolicy)
}

// syncPolicy writes the effective policy into Alcove's protected "policy"
// settings namespace: the snapshot's rules at the top level (Alcove reads
// executors.local.enabled there), plus "_snapshot" with its version.
func (c *Core) syncPolicy(ctx context.Context) error {
	c.policyMu.Lock()
	defer c.policyMu.Unlock()
	c.mu.Lock()
	org, device := c.st.OrgID, c.st.DeviceID
	have := c.st.PolicyETag
	if c.st.SessionsPolicy == nil || !c.st.PermissionSynced || c.claimKeysStale {
		// Saved before the policy's sessions section or permission ceiling
		// was kept (an upgrade), or a claim came signed by a key the policy
		// did not list: fetch the whole policy once instead of a 304.
		have = ""
	}
	c.mu.Unlock()
	var p cloister.Policy
	var etag string
	var changed bool
	err := c.call(ctx, func(tok string) error {
		var err error
		p, etag, changed, err = c.client().Policy(ctx, tok, have)
		return err
	})
	if err != nil || !changed {
		return err
	}
	value := map[string]any{}
	if len(p.Rules) > 0 {
		if err := json.Unmarshal(p.Rules, &value); err != nil {
			return fmt.Errorf("policy rules: %w", err)
		}
	}
	sessPol, _ := json.Marshal(value["sessions"])
	permMax := ""
	if ex, ok := value["executors"].(map[string]any); ok {
		if perm, ok := ex["permission"].(map[string]any); ok {
			permMax, _ = perm["max"].(string)
		}
	}
	value["_snapshot"] = map[string]any{"policy_version": p.PolicyVersion, "org_id": p.OrgID, "org_user_id": p.OrgUserID, "issued_at": p.IssuedAt, "member_claim_keys": p.MemberClaimKeys}
	fitPolicy(value)
	// Write it only while the membership it was fetched for still holds:
	// wipe ends the membership before it clears the policy under memberMu,
	// so either this sees it ended, or wipe clears what this wrote.
	c.memberMu.Lock()
	if !c.member(org, device) {
		c.memberMu.Unlock()
		return nil
	}
	if err := c.h.SettingsWrite(ctx, "policy", value); err != nil {
		c.memberMu.Unlock()
		return fmt.Errorf("writing the policy: %w", err)
	}
	c.mu.Lock()
	c.st.PolicyVersion = p.PolicyVersion
	c.st.SessionsPolicy = sessPol
	c.st.ClaimKeys, c.st.PolicyETag, c.claimKeysStale = p.MemberClaimKeys, etag, false
	c.st.PermissionMax, c.st.PermissionSynced = permMax, true
	c.save()
	c.mu.Unlock()
	c.memberMu.Unlock()
	c.logf("info", "policy v%d applied", p.PolicyVersion)
	if c.sess != nil {
		c.sess.Kick() // the sessions policy may have changed
	}
	c.refreshUI()
	return nil
}

// syncInstances lists the bot instances and registers this device as a
// standby one the first time.
func (c *Core) syncInstances(ctx context.Context) error {
	var list []cloister.Instance
	err := c.call(ctx, func(tok string) error {
		var err error
		list, err = c.client().Instances(ctx, tok)
		return err
	})
	if err != nil {
		return err
	}
	c.mu.Lock()
	dev, name := c.st.DeviceID, c.st.DeviceName
	c.mu.Unlock()
	mine := ""
	for _, in := range list {
		if in.Kind == "device" && in.DeviceID == dev {
			mine = in.InstanceID
		}
	}
	if mine == "" {
		var in cloister.Instance
		err := c.call(ctx, func(tok string) error {
			var err error
			in, err = c.client().Register(ctx, tok, dev, name)
			return err
		})
		if err != nil {
			return fmt.Errorf("registering this device's bot instance: %w", err)
		}
		mine = in.InstanceID
		list = append(list, in)
	}
	active := false
	for _, in := range list {
		active = active || (in.InstanceID == mine && in.State == "active")
	}
	c.mu.Lock()
	if active && !c.st.BotActive {
		// The bot runs here again: what was not taken before is old news.
		c.st.BotNotTaken = nil
	}
	c.instances, c.st.InstanceID, c.st.BotActive = list, mine, active
	c.save()
	c.mu.Unlock()
	// Daily fires the org bot's schedules, and catches its engine up, only
	// while the bot runs here.
	if err := c.link.SetPrimary(ctx, active); err != nil && !errors.Is(err, orglink.ErrNoLink) {
		c.logf("warn", "org.primary: %v", err)
	}
	c.refreshUI()
	return nil
}

// activate makes this device ("device") or the cloud ("cloud") the bot's
// active environment, or a given instance id.
func (c *Core) activate(ctx context.Context, target string, force bool) error {
	c.mu.Lock()
	id := target
	switch target {
	case "device":
		id = c.st.InstanceID
	case "cloud":
		id = ""
		for _, in := range c.instances {
			if in.Kind == "cloud" {
				id = in.InstanceID
			}
		}
	}
	toLocal := id != "" && id == c.st.InstanceID && !c.st.BotActive
	c.mu.Unlock()
	if id == "" {
		return fmt.Errorf("找不到%s的 bot 实例", map[string]string{"device": "本机", "cloud": "云端"}[target])
	}
	// Check the current grant before stopping the working primary.
	if toLocal {
		g, err := c.gatewayToken(ctx, botGrant)
		if err != nil {
			c.logf("warn", "bot gateway grant before switching the main environment: %v", err)
			return errors.New("没有切换主力环境：拿不到组织模型网关的授权。" + orgErrText(err))
		}
		if strings.TrimSpace(g.GatewayURL) == "" || strings.TrimSpace(g.GatewayToken) == "" || !g.ExpiresAt.After(time.Now()) {
			return errors.New("没有切换主力环境：组织模型网关还没配好，请联系组织管理员检查网关地址和授权")
		}
	}
	if err := c.handOverBot(ctx, id); err != nil {
		return err
	}
	err := c.call(ctx, func(tok string) error {
		_, err := c.client().Activate(ctx, tok, id, force)
		return err
	})
	if err != nil {
		return err
	}
	return c.syncInstances(ctx)
}

// leave takes the person out of the organization: Cloister revokes every
// device of theirs (this one included), and the local org data is wiped
// here at once. What the organization kept for them to take along is
// fetched afterwards (export.go).
func (c *Core) leave(ctx context.Context) error {
	// Hand in what was written here before the folders go.
	c.mu.Lock()
	var held []string
	for id, w := range c.st.Workspaces {
		if w.holding() {
			held = append(held, id)
		}
	}
	c.mu.Unlock()
	for _, id := range held {
		if _, err := c.push(ctx, id); err != nil && !errors.Is(err, errReadOnly) {
			// Leaving deletes the folder: not while it holds the only copy
			// of edits.
			return fmt.Errorf("退出前没能把本机的修改同步到组织（%v），这时退出会丢掉这些修改；请稍后再试", err)
		}
	}
	// Files too large to sync exist only here: leaving would delete them.
	c.mu.Lock()
	dirs := map[string]string{}
	for _, w := range c.st.Workspaces {
		dirs[w.Name] = w.Dir
	}
	c.mu.Unlock()
	for name, dir := range dirs {
		if _, skipped, err := scan(dir, nil); err == nil && len(skipped) > 0 {
			return fmt.Errorf("工作区「%s」里有超过 %d MiB 的文件没有同步到组织：%s。退出会删除整个文件夹，请先把这些文件移出该文件夹再退出", name, MaxSyncFile>>20, strings.Join(skipped, "、"))
		}
	}
	c.releaseLeases(ctx)
	err := c.call(ctx, func(tok string) error { return c.client().Leave(ctx, tok) })
	if err != nil && !errors.Is(err, errWiped) && !errors.Is(err, errPending) && !errors.Is(err, errNotJoined) {
		c.logf("warn", "leaving the organization: %v", err)
		return errors.New("没能退出组织：" + orgErrText(err))
	}
	switch {
	case errors.Is(err, errPending):
		// A device still awaiting approval has no org_token to leave with;
		// forgetting it locally is all there is.
		c.logf("info", "left before approval; the pending registration stays with the admin")
		c.wipe("已清除本机的加入申请记录；组织管理员那边仍会看到这条申请。")
	case errors.Is(err, errNotJoined):
		// Signed out: there is no login to leave with, so only this device
		// lets go; the member's other devices stay in the organization.
		c.logf("info", "left while signed out; only this device's org data is cleared")
		c.wipe("已清除本机的组织数据；你的其他设备不受影响。")
	default:
		c.wipe("已退出组织，你所有设备上的组织数据都会被清除。")
	}
	return nil
}

// wipe forgets the membership and every piece of org data on this device
// (PRD F7): the state, the policy snapshot, pending turns, cards and the
// org workspace folders.
func (c *Core) wipe(notice string) {
	c.mu.Lock()
	if c.st.DeviceState == "" {
		c.mu.Unlock()
		return
	}
	dirs := c.takeWorkspaces()
	// Notices daily has not taken yet carry org content and go, except
	// earlier wipe notices (only our own text). What daily already shows
	// is cleared there in one go (org.clear), whatever cloister still
	// remembers of it; then the notice says why.
	var kept []Notice
	for _, n := range c.st.Notices {
		if strings.HasPrefix(n.Item.ID, wipePrefix) {
			kept = append(kept, n)
		}
	}
	seq := c.st.NoticeSeq
	kept = append(kept, Notice{Seq: seq + 1, Clear: true},
		Notice{Seq: seq + 2, Item: alcove.InboxItem{ID: fmt.Sprintf("%s%d", wipePrefix, time.Now().UnixNano()), Kind: "message", Text: notice, TS: now()}})
	c.st = State{Server: c.st.Server, DeviceName: c.st.DeviceName, Deleting: c.st.Deleting, Notices: kept, NoticeSeq: seq + 2, Exports: c.keepExport()}
	c.project = projectView{}
	c.token, c.tokenExp, c.instances, c.streaming, c.claimErr = "", time.Time{}, nil, false, ""
	c.forgeNeed, c.forgeBind = nil, nil
	c.peers, c.peerViews = nil, nil
	c.save()
	cancel := c.onCancel
	c.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	c.publishProjectPage()
	if err := os.RemoveAll(c.projectFilesDir()); err != nil {
		c.logf("warn", "clearing project preview files: %v", err)
	}
	c.removeDirsAfterSyncs(dirs)
	ctx, done := context.WithTimeout(context.Background(), 10*time.Second)
	defer done()
	c.memberMu.Lock()
	if err := c.h.SettingsWrite(ctx, "policy", nil); err != nil {
		c.logf("error", "clearing the policy: %v", err)
	}
	if err := c.h.SettingsWrite(ctx, MemberNS, nil); err != nil {
		c.logf("error", "clearing the member claim: %v", err)
	}
	c.memberMu.Unlock()
	c.spawn(func() { c.flushNotices() })
	c.h.Log("warn", notice)
	select {
	case c.exportKick <- struct{}{}:
	default:
	}
	c.wake()
	c.refreshUI()
}

// signOut forgets the membership's login after Cloister refused the
// refresh token without saying the device was revoked. Unlike wipe it keeps
// the org folders (and their unsynced edits) and what they are: joining the
// same organization again picks them up, leaving deletes them, and the
// workspace key's offline grace still applies (checkKeyExpiry). The leases
// this device held go with the login; the folders are read-only until it
// joins again and takes them anew.
func (c *Core) signOut() {
	c.mu.Lock()
	if !c.inOrgLocked() {
		c.mu.Unlock()
		return
	}
	c.st.DeviceState, c.st.RefreshToken = stateSignedOut, ""
	c.st.BotActive, c.st.BotLease = false, ""
	var ids []string
	for id, w := range c.st.Workspaces {
		w.LeaseToken, w.Holder = "", cloister.Holder{}
		ids = append(ids, id)
	}
	c.project = projectView{}
	c.token, c.tokenExp, c.instances, c.streaming, c.claimErr, c.lastErr = "", time.Time{}, nil, false, "", ""
	c.peers, c.peerViews = nil, nil
	c.gw = nil
	c.save()
	cancel := c.onCancel
	c.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	for _, id := range ids {
		c.leaseSettled(id)
	}
	c.spawn(func() {
		ctx, done := context.WithTimeout(context.Background(), 10*time.Second)
		defer done()
		if err := c.link.SetPrimary(ctx, false); err != nil && !errors.Is(err, orglink.ErrNoLink) {
			c.logf("warn", "org.primary: %v", err)
		}
	})
	c.post(alcove.InboxItem{ID: fmt.Sprintf("signed-out-%d", time.Now().UnixNano()), Kind: "message", Text: signedOutText})
	c.h.Log("warn", "the organization login of this device is no longer valid; org folders kept until it joins again")
	c.publishProjectPage()
	c.refreshUI()
}

// takeOverLocked runs when a device that was signed out joins again: the
// same member of the same organization keeps the folders it had, anyone or
// anything else gets none of them (they are deleted like at a wipe, and
// the old membership's state goes). It returns the folders to delete; the
// caller holds mu.
func (c *Core) takeOverLocked(g cloister.Grant) []orgDir {
	if c.st.DeviceState != stateSignedOut || (g.OrgID == c.st.OrgID && g.OrgUserID == c.st.OrgUserID) {
		return nil
	}
	dirs := c.takeWorkspaces()
	var kept []Notice
	for _, n := range c.st.Notices {
		if strings.HasPrefix(n.Item.ID, wipePrefix) {
			kept = append(kept, n)
		}
	}
	c.st = State{Server: c.st.Server, DeviceName: c.st.DeviceName, Deleting: c.st.Deleting, Notices: kept, NoticeSeq: c.st.NoticeSeq, Exports: c.st.Exports}
	return dirs
}

// orgErrText says in plain words what went wrong talking to the
// organization service; the caller logs the error itself.
func orgErrText(err error) string {
	var e *cloister.Error
	switch {
	case errors.As(err, &e) && e.Status >= 500:
		return "组织服务暂时不可用，稍后会自动重试。"
	case errors.As(err, &e):
		return rejectText(e)
	case unreachable(err):
		return "连不上组织服务，请检查网络或 VPN，恢复后会自动重连。"
	case errors.Is(err, errNotJoined), errors.Is(err, errPending), errors.Is(err, errWiped):
		return err.Error() + "。"
	}
	return "和组织服务通信时出错，稍后会自动重试。"
}

// streamErrText is orgErrText for the event stream ending.
func streamErrText(err error) string {
	var e *cloister.Error
	if !errors.As(err, &e) && !unreachable(err) {
		return "和组织服务的连接断开了，稍后会自动重连。"
	}
	return orgErrText(err)
}

// rejectText is a 4xx answer of the organization service in plain words.
func rejectText(e *cloister.Error) string {
	switch e.Code {
	case "revoked":
		if e.DeviceState == "rejected" {
			return "组织管理员没有批准这台设备。"
		}
		return "本设备已被组织撤销。"
	case "unauthorized":
		return "本设备的组织登录已失效，请重新扫码加入。"
	case "device_pending":
		return "这台设备还在等待组织管理员批准。"
	case "forbidden":
		return "组织暂不允许在本机运行：组织策略不允许这样做。"
	case "not_found":
		return "组织服务里找不到要用的内容，可能已被删除。"
	case "invalid_request":
		return "组织服务没有接受这次请求，请升级 Alcove 后再试。"
	}
	return "组织服务没有接受这次请求，请稍后再试；一直这样的话请联系组织管理员。"
}

// unreachable reports whether err means no HTTP answer came at all.
func unreachable(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) {
		return false
	}
	var ne net.Error
	var ue *url.Error
	return errors.As(err, &ue) || errors.As(err, &ne) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF)
}

func jsonUnmarshal(b []byte, v any) error { return json.Unmarshal(b, v) }

// BoardSession uses the same refresh owner as the other organization calls.
// Never send credentials to an address supplied by the caller.
func (c *Core) BoardSession(ctx context.Context, server, device string) (string, error) {
	var session string
	err := c.call(ctx, func(token string) error {
		c.mu.Lock()
		st := c.st
		c.mu.Unlock()
		if device == "" || st.DeviceID != device || st.Server != server || st.DeviceState != "approved" {
			return errors.New("organization device changed")
		}
		client := &cloister.Client{AccessURL: st.Server, HTTP: c.cfg.HTTP}
		var err error
		session, err = client.BoardSession(ctx, token)
		return err
	})
	if err != nil {
		return "", errors.New("无法建立连廊看板会话")
	}
	return session, nil
}

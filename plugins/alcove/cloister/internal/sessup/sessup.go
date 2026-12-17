// Package sessup uploads the conversations of organization workspaces to
// Cloister's session repository (Charter ADR 0013 §5). Alcove keeps the
// conversation (its session ledger is the queue) and masks it on the
// device before handing it out (sessions.read); this package keeps, per
// conversation, a cursor (the last seq Cloister confirmed) and at most one
// pending segment, both in its data directory:
//
//   - A segment is written to disk before it is sent and resent byte for
//     byte until Cloister confirms it, however many restarts and turns come
//     in between, so its segment_id never changes.
//   - A 409 lists Cloister's segments past the offset: one whose segment_id
//     is the pending segment's confirms it (the answer was lost; the body
//     may differ there, server-side NER masks again). With no pending
//     segment (the data directory lost it), segments whose seqs follow the
//     cursor without a gap are taken as this device's own: only the first
//     writing device may write a session. Anything else stops the
//     conversation's upload and says so; Cloister is right.
//   - A Cloister without the session repository (404, or an API version
//     below 1.10.0) gets nothing; the conversations wait on the device and
//     the check is repeated daily (Config.Probe). Once it is there, every
//     conversation is uploaded from where its cursor is.
package sessup

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	alcove "github.com/yiyiSmallti/precinct-dovetail/sdk/alcove-plugin-go"

	"github.com/yiyiSmallti/precinct-dovetail/plugins/alcove/cloister/internal/cloister"
)

// Host is the session_export part of Alcove.
type Host interface {
	SessionsConfigure(ctx context.Context, workspaceID, upload, notice string, pending int) error
	SessionsList(ctx context.Context, workspaceID, since string) ([]alcove.SessionInfo, error)
	SessionsRead(ctx context.Context, workspaceID, sessionID string, fromSeq, limit int, r alcove.SessionRedaction) (alcove.SessionPage, error)
}

// Server is Cloister, each call with a fresh org token.
type Server interface {
	Health(ctx context.Context) (cloister.Health, error)
	Config(ctx context.Context) (cloister.SessionsConfig, error)
	Put(ctx context.Context, id string, manifest map[string]any) error
	Append(ctx context.Context, id string, offset int, segmentID string, body []byte) (cloister.AppendResult, error)
	End(ctx context.Context, id string, body map[string]any) error
}

// Workspace is an organization workspace as the uploader needs it.
type Workspace struct {
	AlcoveID  string
	CloudID   string // "" for a project repository or file workspace
	DataClass string
	Project   string
	OrgName   string
}

// Link is what the plugin knows about one of its own sessions (task-<id>):
// the project Issue it runs.
type Link struct {
	Project, Issue, Ticket string
	Generation             int
}

// Policy is the sessions section of the organization policy.
type Policy struct {
	Upload           string            `json:"upload"`
	IncludeReasoning bool              `json:"include_reasoning"`
	Redaction        map[string]string `json:"redaction"`
}

// Config is fixed for the uploader's life.
type Config struct {
	Dir    string // <plugin data>/sessions
	Host   Host
	Server Server
	Log    func(level, msg string)
	// Workspaces lists the organization workspaces; Policy is the current
	// sessions policy; LinkOf names the project Issue of a plugin session.
	Workspaces func() []Workspace
	// Policy is the organization's sessions policy; Upload "" means it is
	// not known yet, and nothing goes up until it is.
	Policy func() Policy
	LinkOf func(workspaceID, taskID string) (Link, bool)
	// ServerID names the Cloister the uploads go to: what was learned of
	// another one (no session repository) does not hold for it.
	ServerID func() string
	// Pace is the pause between segments of a backlog (default 10 s);
	// Probe how often a Cloister without the repository is asked again
	// (default 24 h); Retry the pause after a failure (default 30 s).
	Pace, Probe, Retry time.Duration
	// MaxSegment bounds a segment's body (default 4 MiB).
	MaxSegment int
}

// Session is one conversation's upload state.
type Session struct {
	Workspace string `json:"workspace"`
	Task      string `json:"task,omitempty"`
	// Cursor is the last seq Cloister confirmed.
	Cursor int `json:"cursor"`
	// HostSeq is the last seq Alcove reported.
	HostSeq int `json:"hostSeq"`
	// Manifest is the hash of the manifest last stored in Cloister.
	Manifest string `json:"manifest,omitempty"`
	Ended    bool   `json:"ended,omitempty"`
	// Stopped says why this conversation is not uploaded any more.
	Stopped string `json:"stopped,omitempty"`
}

// Pending is the one segment of a conversation sent and not confirmed.
type Pending struct {
	Offset    int    `json:"offset"`
	FirstSeq  int    `json:"firstSeq"`
	LastSeq   int    `json:"lastSeq"`
	SegmentID string `json:"segmentId"`
	Body      string `json:"body"`
	// Adoptable: the segment was cut with no segment pending before it, so
	// if Cloister already holds others at its offset, one sent earlier was
	// lost with the data directory and those are this device's own. Kept
	// on disk so a retry or a restart before the 409 keeps it.
	Adoptable bool `json:"adoptable,omitempty"`
}

type state struct {
	Sessions map[string]*Session `json:"sessions"` // by repository session id
	// Unsupported: the Cloister has no session repository; Probed is when
	// that was last checked.
	Unsupported bool      `json:"unsupported,omitempty"`
	Probed      time.Time `json:"probed,omitempty"`
	// ProbedServer is the Cloister Probed asked.
	ProbedServer string `json:"probedServer,omitempty"`
	Key          string `json:"key,omitempty"`
	KeyID        string `json:"keyId,omitempty"`
	// KeyOrg is the organization Key belongs to: after leaving one and
	// joining another, the new one's key is fetched.
	KeyOrg string `json:"keyOrg,omitempty"`
}

// Uploader runs the uploads.
type Uploader struct {
	cfg  Config
	mu   sync.Mutex
	st   state
	kick chan struct{}
	// runMu: one pass at a time.
	runMu sync.Mutex
	// reconciled lists the workspaces whose conversations were listed
	// (under runMu): a workspace that becomes eligible later is listed at
	// the next pass.
	reconciled map[string]bool
	// oldServer is set once Cloister refused idle in a manifest: one
	// before API 1.12.0, whose sessions are running between turns too.
	oldServer atomic.Bool
}

// New loads the state.
func New(cfg Config) (*Uploader, error) {
	if cfg.Pace <= 0 {
		cfg.Pace = 10 * time.Second
	}
	if cfg.Probe <= 0 {
		cfg.Probe = 24 * time.Hour
	}
	if cfg.Retry <= 0 {
		cfg.Retry = 30 * time.Second
	}
	if cfg.MaxSegment <= 0 {
		cfg.MaxSegment = 4 << 20
	}
	if cfg.Log == nil {
		cfg.Log = func(string, string) {}
	}
	if err := os.MkdirAll(filepath.Join(cfg.Dir, "pending"), 0o700); err != nil {
		return nil, err
	}
	u := &Uploader{cfg: cfg, kick: make(chan struct{}, 1), st: state{Sessions: map[string]*Session{}}}
	b, err := os.ReadFile(filepath.Join(cfg.Dir, "state.json"))
	switch {
	case err == nil:
		if err := json.Unmarshal(b, &u.st); err != nil {
			return nil, fmt.Errorf("sessions state: %w", err)
		}
		if u.st.Sessions == nil {
			u.st.Sessions = map[string]*Session{}
		}
	case !errors.Is(err, os.ErrNotExist):
		return nil, err
	}
	return u, nil
}

func (u *Uploader) logf(level, f string, a ...any) {
	u.cfg.Log(level, "sessions: "+fmt.Sprintf(f, a...))
}

func (u *Uploader) saveLocked() error {
	b, err := json.MarshalIndent(u.st, "", "  ")
	if err != nil {
		return err
	}
	return writeFile(filepath.Join(u.cfg.Dir, "state.json"), b)
}

func writeFile(p string, b []byte) error {
	tmp := p + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(b); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

func (u *Uploader) pendingPath(id string) string {
	return filepath.Join(u.cfg.Dir, "pending", strings.NewReplacer("/", "_", "\\", "_", "..", "_").Replace(id)+".json")
}

func (u *Uploader) loadPending(id string) (*Pending, error) {
	b, err := os.ReadFile(u.pendingPath(id))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var p Pending
	if err := json.Unmarshal(b, &p); err != nil {
		return nil, err
	}
	return &p, nil
}

// PaceDuration is the pause Pass asks for while a backlog remains.
func (u *Uploader) PaceDuration() time.Duration { return u.cfg.Pace }

// Changed is onSessionChanged.
func (u *Uploader) Changed(ev alcove.SessionChanged) {
	u.mu.Lock()
	s := u.st.Sessions[ev.SessionID]
	if s == nil {
		s = &Session{Workspace: ev.WorkspaceID}
		u.st.Sessions[ev.SessionID] = s
	}
	if ev.Seq > s.HostSeq {
		s.HostSeq = ev.Seq
	}
	if ev.Reason == "end" {
		s.Ended = true
	}
	u.saveLocked()
	u.mu.Unlock()
	u.Kick()
}

// Kick asks for a pass soon.
func (u *Uploader) Kick() {
	select {
	case u.kick <- struct{}{}:
	default:
	}
}

// Run passes until ctx ends: on each kick, after a failure, and while a
// backlog remains. The first pass lists every workspace's conversations.
func (u *Uploader) Run(ctx context.Context) {
	for {
		wait, err := u.Pass(ctx)
		if err != nil && ctx.Err() == nil {
			u.logf("warn", "%v", err)
			wait = u.cfg.Retry
		}
		var timer <-chan time.Time
		if wait > 0 {
			timer = time.After(wait)
		}
		select {
		case <-ctx.Done():
			return
		case <-u.kick:
		case <-timer:
		}
	}
}

// reconcileLocked asks Alcove for the conversations of each workspace not
// listed yet (all of them after a start, then each one that becomes an
// organization workspace), so what grew while the plugin was not running,
// or before the workspace was the organization's, is found (and the notice
// line set). The caller holds runMu.
func (u *Uploader) reconcileLocked(ctx context.Context, wss []Workspace, pol Policy) (failed bool) {
	if u.reconciled == nil {
		u.reconciled = map[string]bool{}
	}
	for _, w := range wss {
		if u.reconciled[w.AlcoveID] {
			continue
		}
		list, err := u.cfg.Host.SessionsList(ctx, w.AlcoveID, "")
		if err != nil {
			u.logf("warn", "listing the sessions of %s: %v", w.AlcoveID, err)
			failed = true
			continue
		}
		u.reconciled[w.AlcoveID] = true
		u.mu.Lock()
		for _, si := range list {
			s := u.st.Sessions[si.SessionID]
			if s == nil {
				s = &Session{Workspace: w.AlcoveID}
				u.st.Sessions[si.SessionID] = s
			}
			s.Task = si.TaskID
			if si.Seq > s.HostSeq {
				s.HostSeq = si.Seq
			}
			if si.Status == "done" {
				s.Ended = true
			}
		}
		u.saveLocked()
		u.mu.Unlock()
		u.configure(ctx, w, pol)
	}
	return failed
}

// configure tells Alcove whether a workspace uploads and what its notice
// line says.
func (u *Uploader) configure(ctx context.Context, w Workspace, pol Policy) {
	upload := "required"
	if pol.Upload == "off" {
		upload = "off"
	}
	u.mu.Lock()
	pending := 0
	for _, s := range u.st.Sessions {
		if s.Workspace == w.AlcoveID && s.Stopped == "" {
			pending += max(s.HostSeq-s.Cursor, 0)
		}
	}
	old := u.st.Unsupported
	u.mu.Unlock()
	org := w.OrgName
	if org == "" {
		org = "组织"
	}
	notice := "这个工作区里的会话会上传到连廊（" + org + "）"
	if old {
		notice = "会话暂存本机，连廊升级后上传"
	}
	if err := u.cfg.Host.SessionsConfigure(ctx, w.AlcoveID, upload, notice, pending); err != nil {
		u.logf("warn", "configuring %s: %v", w.AlcoveID, err)
	}
}

// Pass uploads at most one segment of each conversation that has one to
// send and returns how long to wait before the next pass (0: until a
// kick).
func (u *Uploader) Pass(ctx context.Context) (time.Duration, error) {
	u.runMu.Lock()
	defer u.runMu.Unlock()
	wss := u.cfg.Workspaces()
	if len(wss) == 0 {
		return 0, nil
	}
	pol := u.cfg.Policy()
	if pol.Upload == "" {
		return 0, nil // the policy is not known yet: woken when it is
	}
	failed := u.reconcileLocked(ctx, wss, pol)
	var wait time.Duration
	var err error
	if pol.Upload == "off" {
		u.notices(ctx, wss, pol) // the notice line goes
	} else {
		wait, err = u.passLocked(ctx, wss, pol, "")
	}
	if failed && err == nil && (wait == 0 || wait > u.cfg.Retry) {
		wait = u.cfg.Retry // a workspace could not be listed: try again
	}
	return wait, err
}

// Drop is the last of a workspace about to be deleted: a bounded push of
// what its conversations still hold (w is passed in, as the workspace has
// already left the membership's lists), then its upload state goes. It
// returns how many events never went up. Without the membership (upload
// false) nothing is sent.
func (u *Uploader) Drop(ctx context.Context, w Workspace, upload bool) int {
	if upload && u.lockRun(ctx) {
		pol := u.cfg.Policy()
		for pol.Upload != "off" && pol.Upload != "" && ctx.Err() == nil {
			wait, err := u.passLocked(ctx, []Workspace{w}, pol, w.AlcoveID)
			if err != nil || wait != u.cfg.Pace {
				break
			}
		}
		delete(u.reconciled, w.AlcoveID)
		u.runMu.Unlock()
	}
	return u.Forget(w.AlcoveID)
}

// lockRun takes runMu unless ctx ends first (a pass can be under way, even
// in the caller's own call chain).
func (u *Uploader) lockRun(ctx context.Context) bool {
	for !u.runMu.TryLock() {
		select {
		case <-ctx.Done():
			return false
		case <-time.After(20 * time.Millisecond):
		}
	}
	return true
}

// passLocked is a pass over wss (only the conversations of workspace only,
// when set). The caller holds runMu.
func (u *Uploader) passLocked(ctx context.Context, wss []Workspace, pol Policy, only string) (time.Duration, error) {
	notices := func() {
		if only == "" {
			u.notices(ctx, wss, pol)
		}
	}
	if ok, err := u.supported(ctx); !ok || err != nil {
		if err == nil {
			notices()
		}
		return u.cfg.Probe, err
	}
	key, err := u.key(ctx, wss[0].OrgName)
	if cloister.Status(err) == http.StatusNotFound {
		// Says 1.10.0 but has no session repository: wait like an old one.
		u.markUnsupported()
		notices()
		return u.cfg.Probe, nil
	}
	if err != nil {
		return 0, err
	}
	ws := map[string]Workspace{}
	for _, w := range wss {
		ws[w.AlcoveID] = w
	}
	u.mu.Lock()
	var ids []string
	for id, s := range u.st.Sessions {
		if s.Stopped != "" || ws[s.Workspace].AlcoveID == "" || only != "" && s.Workspace != only {
			continue
		}
		p, _ := u.loadPending(id)
		if p != nil || s.HostSeq > s.Cursor || (s.Ended && s.Manifest != "ended") {
			ids = append(ids, id)
		}
	}
	u.mu.Unlock()
	sort.Strings(ids)
	more := false
	var errs []error
	for _, id := range ids {
		m, err := u.upload(ctx, ws, id, key, pol)
		if err != nil {
			if cloister.Status(err) == http.StatusNotFound {
				u.markUnsupported()
				notices()
				return u.cfg.Probe, nil
			}
			errs = append(errs, fmt.Errorf("session %s: %w", id, err))
			continue
		}
		more = more || m
	}
	notices()
	if len(errs) > 0 {
		return 0, errors.Join(errs...)
	}
	if more {
		return u.cfg.Pace, nil
	}
	return 0, nil
}

func (u *Uploader) notices(ctx context.Context, wss []Workspace, pol Policy) {
	for _, w := range wss {
		u.configure(ctx, w, pol)
	}
}

func (u *Uploader) serverID() string {
	if u.cfg.ServerID == nil {
		return ""
	}
	return u.cfg.ServerID()
}

func (u *Uploader) markUnsupported() {
	u.mu.Lock()
	u.st.Unsupported, u.st.Probed, u.st.ProbedServer = true, time.Now(), u.serverID()
	u.saveLocked()
	u.mu.Unlock()
	u.logf("info", "Cloister has no session repository yet: sessions wait on this device")
}

// supported checks the API version once, then again every Probe while the
// answer is no.
func (u *Uploader) supported(ctx context.Context) (bool, error) {
	server := u.serverID()
	u.mu.Lock()
	unsupported, probed := u.st.Unsupported, u.st.Probed
	if u.st.ProbedServer != server {
		unsupported, probed = false, time.Time{} // another Cloister: ask it
	}
	u.mu.Unlock()
	if !unsupported && !probed.IsZero() {
		return true, nil
	}
	if unsupported && time.Since(probed) < u.cfg.Probe {
		return false, nil
	}
	h, err := u.cfg.Server.Health(ctx)
	if err != nil {
		return false, err
	}
	ok := cloister.VersionAtLeast(h.Version, cloister.SessionsAPI)
	u.mu.Lock()
	was := u.st.Unsupported && u.st.ProbedServer == server
	u.st.Unsupported, u.st.Probed, u.st.ProbedServer = !ok, time.Now(), server
	u.saveLocked()
	u.mu.Unlock()
	if ok && was {
		u.logf("info", "Cloister %s has the session repository: uploading what waited", h.Version)
	}
	return ok, nil
}

func (u *Uploader) key(ctx context.Context, org string) (string, error) {
	u.mu.Lock()
	k, kOrg := u.st.Key, u.st.KeyOrg
	u.mu.Unlock()
	if k != "" && kOrg == org {
		return k, nil
	}
	c, err := u.cfg.Server.Config(ctx)
	if err != nil {
		return "", err
	}
	if raw, err := base64.StdEncoding.DecodeString(c.RedactionKey); err != nil || len(raw) < 16 {
		return "", errors.New("Cloister gave no usable session key")
	}
	u.mu.Lock()
	u.st.Key, u.st.KeyID, u.st.KeyOrg = c.RedactionKey, c.KeyID, org
	u.saveLocked()
	u.mu.Unlock()
	return c.RedactionKey, nil
}

// upload sends one segment of a conversation (the pending one first) and
// reports whether more is left.
func (u *Uploader) upload(ctx context.Context, wss map[string]Workspace, id, key string, pol Policy) (bool, error) {
	u.mu.Lock()
	ps := u.st.Sessions[id]
	if ps == nil {
		u.mu.Unlock()
		return false, nil // forgotten meanwhile (its workspace is being deleted)
	}
	s := *ps
	u.mu.Unlock()
	w := wss[s.Workspace]
	red := alcove.SessionRedaction{Key: key, Kinds: pol.Redaction, IncludeReasoning: pol.IncludeReasoning}
	p, err := u.loadPending(id)
	if err != nil {
		return false, err
	}
	var page alcove.SessionPage
	if p == nil && s.HostSeq > s.Cursor {
		page, err = u.cfg.Host.SessionsRead(ctx, w.AlcoveID, id, s.Cursor+1, 2000, red)
		if err != nil {
			return false, err
		}
	} else {
		// The manifest only: read nothing past the cursor.
		page, err = u.cfg.Host.SessionsRead(ctx, w.AlcoveID, id, max(s.HostSeq, s.Cursor)+1, 1, red)
		if err != nil {
			return false, err
		}
	}
	if err := u.putManifest(ctx, w, id, &s, page); err != nil {
		return false, err
	}
	if p == nil && len(page.Events) > 0 {
		p = u.segment(id, s.Cursor, page.Events)
		b, _ := json.Marshal(p)
		// Under mu, as Forget removes pending files: a conversation forgotten
		// while this pass waited on Cloister (its workspace being deleted)
		// gets no pending segment written back.
		u.mu.Lock()
		if u.st.Sessions[id] == nil {
			u.mu.Unlock()
			return false, nil
		}
		err := writeFile(u.pendingPath(id), b)
		u.mu.Unlock()
		if err != nil {
			return false, err
		}
	}
	if p != nil {
		if err := u.send(ctx, id, p); err != nil {
			return false, err
		}
	}
	u.mu.Lock()
	cur := u.st.Sessions[id]
	if cur == nil {
		u.mu.Unlock()
		return false, nil
	}
	if page.LastSeq > cur.HostSeq {
		cur.HostSeq = page.LastSeq
	}
	left := cur.HostSeq > cur.Cursor && cur.Stopped == ""
	done := cur.Ended && !left && cur.Stopped == "" && cur.Manifest != "ended"
	u.mu.Unlock()
	if done {
		body := map[string]any{"ended_at": page.Manifest["endedAt"], "status": "done"}
		if body["ended_at"] == nil {
			body["ended_at"] = time.Now().UTC().Format(time.RFC3339Nano)
		}
		if err := u.cfg.Server.End(ctx, id, body); err != nil {
			return false, err
		}
		u.mu.Lock()
		if cur := u.st.Sessions[id]; cur != nil {
			cur.Manifest = "ended"
		}
		u.saveLocked()
		u.mu.Unlock()
	}
	return left, nil
}

// segment builds the next segment from events (seq cursor+1 on), cut at
// MaxSegment.
func (u *Uploader) segment(id string, cursor int, events []json.RawMessage) *Pending {
	var body []byte
	last := cursor
	for _, e := range events {
		var head struct {
			Seq int `json:"seq"`
		}
		if json.Unmarshal(e, &head) != nil || head.Seq != last+1 {
			break // never send a gap
		}
		if len(body) > 0 && len(body)+len(e)+1 > u.cfg.MaxSegment {
			break
		}
		body = append(append(body, e...), '\n')
		last = head.Seq
	}
	sum := sha256.Sum256(body)
	return &Pending{Offset: cursor, FirstSeq: cursor + 1, LastSeq: last, Adoptable: true,
		SegmentID: fmt.Sprintf("%s:%d-%d:%s", id, cursor+1, last, hex.EncodeToString(sum[:])), Body: string(body)}
}

func (u *Uploader) putManifest(ctx context.Context, w Workspace, id string, s *Session, page alcove.SessionPage) error {
	m := page.Manifest
	man := map[string]any{
		"workspace_id": w.CloudID, "tasks": m["tasks"], "agent_sessions": m["agentSessions"], "kind": m["kind"],
		"runtime": m["runtime"], "executor": m["executor"], "mode": m["mode"], "started_at": m["startedAt"],
		"status": u.manifestStatus(m["status"]), "data_class": w.DataClass,
		"redaction": map[string]any{"version": page.Redaction.Version, "hits": page.Redaction.Hits},
	}
	if w.CloudID == "" {
		man["workspace_id"] = "alcove:" + w.AlcoveID
	}
	for k, v := range map[string]string{"model": "model", "worktree": "worktree", "branch": "branch", "base": "base", "title": "title", "endedAt": "ended_at"} {
		if x, ok := m[k]; ok && x != "" {
			man[v] = x
		}
	}
	if w.Project != "" {
		man["project_id"] = w.Project
	}
	// A coding card's sessions name their Issue in the manifest itself
	// (Alcove's code-owner / code-review, ADR 0013 S5).
	for k, v := range map[string]string{"project": "project_id", "issue": "issue_id", "ticket": "ticket_id", "card": "card"} {
		if x, ok := m[k].(string); ok && x != "" {
			man[v] = x
		}
	}
	if g, ok := m["generation"].(float64); ok && g >= 1 {
		man["generation"] = int(g)
	}
	task, _ := m["tasks"].([]any)
	if _, linked := man["issue_id"]; !linked && len(task) > 0 && u.cfg.LinkOf != nil {
		if t, ok := task[0].(string); ok {
			if l, ok := u.cfg.LinkOf(w.AlcoveID, t); ok {
				man["project_id"], man["issue_id"], man["ticket_id"], man["generation"] = l.Project, l.Issue, l.Ticket, l.Generation
				man["kind"] = "issue-run"
			}
		}
	}
	h := manifestHash(man)
	if s.Manifest == h || s.Manifest == "ended" {
		return nil
	}
	err := u.cfg.Server.Put(ctx, id, man)
	if err != nil && man["status"] == "idle" && cloister.Status(err) == http.StatusBadRequest && strings.Contains(err.Error(), "/status") {
		// A Cloister before 1.12.0 knows no idle: between turns is
		// running there, as every client sent before.
		u.oldServer.Store(true)
		man["status"] = "running"
		h = manifestHash(man)
		err = u.cfg.Server.Put(ctx, id, man)
	}
	if err != nil {
		if cloister.Status(err) == http.StatusForbidden {
			u.stop(id, "连廊拒绝了这台设备写这个会话（它在别的设备上开始过）")
		}
		return err
	}
	u.mu.Lock()
	if cur := u.st.Sessions[id]; cur != nil {
		cur.Manifest = h
	}
	s.Manifest = h
	u.saveLocked()
	u.mu.Unlock()
	return nil
}

// send posts the pending segment and settles it.
func (u *Uploader) send(ctx context.Context, id string, p *Pending) error {
	_, err := u.cfg.Server.Append(ctx, id, p.Offset, p.SegmentID, []byte(p.Body))
	if err == nil {
		return u.confirm(id, p.LastSeq, "")
	}
	c, ok := cloister.Conflict(err)
	if !ok {
		if cloister.Status(err) == http.StatusForbidden {
			u.stop(id, "连廊拒绝了这台设备写这个会话")
		}
		return err
	}
	for _, seg := range c.Segments {
		if seg.SegmentID == p.SegmentID {
			// Written before; the answer was lost.
			return u.confirm(id, seg.LastSeq, "")
		}
	}
	if p.Adoptable {
		// No segment was pending on disk before this one was cut: one
		// sent earlier was lost with the data directory.
		if next, ok := u.adopt(p.Offset, c); ok {
			return u.confirm(id, next, fmt.Sprintf("session %s: took Cloister's segments up to seq %d as this device's (the pending segment was lost)", id, next))
		}
	}
	u.stop(id, fmt.Sprintf("连廊上这个会话已有 %d 条，与本机待传的段（offset %d，%s）对不上；以连廊为准，本机停传", c.Length, p.Offset, p.SegmentID))
	return fmt.Errorf("offset conflict on %s", id)
}

// confirm moves the cursor, drops the pending segment and, when the
// pending segment was lost but Cloister holds segments right after the
// cursor, takes those as this device's (adopted).
func (u *Uploader) confirm(id string, last int, adopted string) error {
	if err := os.Remove(u.pendingPath(id)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	s := u.st.Sessions[id]
	if s == nil {
		return nil
	}
	if last > s.Cursor {
		s.Cursor = last
	}
	if adopted != "" {
		u.logf("info", "%s", adopted)
	}
	return u.saveLocked()
}

func (u *Uploader) stop(id, why string) {
	u.mu.Lock()
	if s := u.st.Sessions[id]; s != nil {
		s.Stopped = why
	}
	u.saveLocked()
	u.mu.Unlock()
	u.logf("error", "session %s: %s", id, why)
}

// Adopt handles a 409 when no segment is pending: Cloister's segments
// that follow the cursor seq by seq are this device's own (only the first
// writing device may write), so the cursor moves past them.
func (u *Uploader) adopt(cursor int, c cloister.SessionConflict) (int, bool) {
	next := cursor
	for _, seg := range c.Segments {
		if seg.FirstSeq != next+1 || seg.LastSeq < seg.FirstSeq {
			return cursor, false
		}
		next = seg.LastSeq
	}
	if next != c.Length {
		return cursor, false
	}
	return next, next > cursor
}

// Stalled lists the conversations whose upload stopped, with why.
func (u *Uploader) Stalled() map[string]string {
	u.mu.Lock()
	defer u.mu.Unlock()
	out := map[string]string{}
	for id, s := range u.st.Sessions {
		if s.Stopped != "" {
			out[id] = s.Stopped
		}
	}
	return out
}

// State returns a conversation's upload state (tests, the settings page).
func (u *Uploader) State(id string) (Session, bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	s, ok := u.st.Sessions[id]
	if !ok {
		return Session{}, false
	}
	return *s, true
}

// Forget drops the upload state of an organization workspace (it is being
// deleted: what did not go up is organization data that does not stay on
// the device) and returns how many events never went up.
func (u *Uploader) Forget(workspaceID string) int {
	u.mu.Lock()
	defer u.mu.Unlock()
	lost := 0
	for id, s := range u.st.Sessions {
		if s.Workspace != workspaceID {
			continue
		}
		lost += max(s.HostSeq-s.Cursor, 0)
		// A write cut off before its rename leaves the segment in the
		// temporary file: organization data too.
		p := u.pendingPath(id)
		os.Remove(p)
		os.Remove(p + ".tmp")
		delete(u.st.Sessions, id)
	}
	u.saveLocked()
	return lost
}

// manifestStatus is Alcove's session status as the manifest carries it:
// idle (between turns, waiting for the next input; Cloister API 1.12.0) as
// is, except to a Cloister known to predate it, which takes running.
func (u *Uploader) manifestStatus(v any) any {
	if v == "idle" && u.oldServer.Load() {
		return "running"
	}
	return v
}

// manifestHash identifies a manifest's content; the redaction hits change
// with every page and do not make a new manifest.
func manifestHash(man map[string]any) string {
	stable := map[string]any{}
	for k, v := range man {
		if k != "redaction" {
			stable[k] = v
		}
	}
	hb, _ := json.Marshal(stable)
	sum := sha256.Sum256(hb)
	return hex.EncodeToString(sum[:8])
}

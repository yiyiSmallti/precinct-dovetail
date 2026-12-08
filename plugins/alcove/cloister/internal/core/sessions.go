package core

import (
	"context"
	"encoding/json"
	"path/filepath"
	"sort"
	"strings"
	"time"

	alcove "github.com/yiyiSmallti/precinct-dovetail/sdk/alcove-plugin-go"

	"github.com/yiyiSmallti/precinct-dovetail/plugins/alcove/cloister/internal/cloister"
	"github.com/yiyiSmallti/precinct-dovetail/plugins/alcove/cloister/internal/sessup"
)

// The session repository (Charter ADR 0013): every conversation of an
// organization workspace on this device goes up to Cloister, masked on the
// device by Alcove (session_export). internal/sessup does the uploading;
// this file wires it to the membership, the policy and the workspaces.

// sessServer is Cloister for the uploader, each call with a fresh token.
type sessServer struct{ c *Core }

func (s sessServer) Health(ctx context.Context) (cloister.Health, error) {
	return s.c.client().Health(ctx)
}

func (s sessServer) Config(ctx context.Context) (cloister.SessionsConfig, error) {
	var out cloister.SessionsConfig
	err := s.c.call(ctx, func(tok string) error {
		var err error
		out, err = s.c.client().SessionsConfig(ctx, tok)
		return err
	})
	return out, err
}

func (s sessServer) Put(ctx context.Context, id string, m map[string]any) error {
	return s.c.call(ctx, func(tok string) error { return s.c.client().PutSession(ctx, tok, id, m) })
}

func (s sessServer) Append(ctx context.Context, id string, offset int, seg string, body []byte) (cloister.AppendResult, error) {
	var out cloister.AppendResult
	err := s.c.call(ctx, func(tok string) error {
		var err error
		out, err = s.c.client().AppendSession(ctx, tok, id, offset, seg, body)
		return err
	})
	return out, err
}

func (s sessServer) End(ctx context.Context, id string, body map[string]any) error {
	return s.c.call(ctx, func(tok string) error { return s.c.client().EndSession(ctx, tok, id, body) })
}

// startSessions makes the uploader when Alcove offers session_export.
func (c *Core) startSessions() error {
	h, ok := c.h.(sessup.Host)
	if !ok || !c.cfg.SessionExport {
		return nil
	}
	u, err := sessup.New(sessup.Config{
		Dir: filepath.Join(c.cfg.DataDir, "sessions"), Host: h, Server: sessServer{c},
		Log:        c.h.Log,
		Workspaces: c.sessWorkspaces,
		Policy:     c.sessPolicy,
		LinkOf:     c.sessLink,
		ServerID:   func() string { c.mu.Lock(); defer c.mu.Unlock(); return c.st.Server + "|" + c.cfg.SyncURL },
		Pace:       c.cfg.SessionPace, Probe: c.cfg.SessionProbe, Retry: c.cfg.SessionRetry,
	})
	if err != nil {
		return err
	}
	c.sess = u
	return nil
}

// SessionChanged is onSessionChanged.
func (c *Core) SessionChanged(ev alcove.SessionChanged) {
	if c.sess != nil {
		c.sess.Changed(ev)
	}
}

// Sessions is the uploader (nil without session_export).
func (c *Core) Sessions() *sessup.Uploader { return c.sess }

func (c *Core) sessWorkspaces() []sessup.Workspace {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.sessWorkspacesLocked()
}

// sessWorkspacesLocked lists the workspaces whose conversations go up; the
// caller holds mu.
func (c *Core) sessWorkspacesLocked() []sessup.Workspace {
	if c.st.DeviceState != "approved" {
		return nil
	}
	var out []sessup.Workspace
	for id, w := range c.st.Workspaces {
		if !w.Removed {
			out = append(out, sessup.Workspace{AlcoveID: id, CloudID: w.CloudID, DataClass: w.DataClass, OrgName: c.st.OrgID})
		}
	}
	for id := range c.st.RepoWorkspaces {
		out = append(out, sessup.Workspace{AlcoveID: id, DataClass: "internal", OrgName: c.st.OrgID})
	}
	for id, w := range c.st.FileWorkspaces {
		out = append(out, sessup.Workspace{AlcoveID: id, DataClass: "internal", Project: w.Project, OrgName: c.st.OrgID})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].AlcoveID < out[j].AlcoveID })
	return out
}

// sessKickLocked wakes the uploader when the set of workspaces whose
// conversations go up changed (a membership approved, a workspace marked or
// attached), so their existing conversations are found then rather than at
// their next change. Called from save; the caller holds mu.
func (c *Core) sessKickLocked() {
	if c.sess == nil {
		return
	}
	var sig strings.Builder
	for _, w := range c.sessWorkspacesLocked() {
		sig.WriteString(w.AlcoveID + "\x00")
	}
	if sig.String() != c.sessSig {
		c.sessSig = sig.String()
		c.sess.Kick()
	}
}

func (c *Core) sessPolicy() sessup.Policy {
	c.mu.Lock()
	raw := c.st.SessionsPolicy
	c.mu.Unlock()
	if len(raw) == 0 {
		// Not fetched yet (a fresh membership, or state saved before the
		// sessions section was kept): nothing goes up until it is.
		return sessup.Policy{}
	}
	p := sessup.Policy{Upload: "required"}
	if len(raw) > 0 {
		json.Unmarshal(raw, &p)
	}
	if p.Upload == "" {
		p.Upload = "required"
	}
	return p
}

// sessLink names the project Issue a plugin session runs (device-run
// project tasks, projectlocal.go).
func (c *Core) sessLink(ws, task string) (sessup.Link, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, p := range c.st.ProjectLocal {
		// The manifest names Alcove's task (the session it started); match
		// the Issue's own task id too.
		if p.Workspace == ws && (p.Session == task || p.TaskID == task || "task-"+p.TaskID == task) {
			return sessup.Link{Project: p.ProjectID, Issue: p.IssueID, Ticket: p.TicketID, Generation: p.Generation}, true
		}
	}
	return sessup.Link{}, false
}

// flushSessions pushes what a workspace's conversations still hold (a
// bounded try, only while the membership lasts), then drops their upload
// state: the folder is about to be deleted, and organization data does not
// stay behind (ADR 0013 §5). d carries the workspace as it was before it
// left the lists.
func (c *Core) flushSessions(d orgDir) {
	if c.sess == nil {
		return
	}
	c.mu.Lock()
	member := c.st.DeviceState == "approved"
	c.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	// A deletion recovered at start (loadWorkspaces) has no upload
	// metadata: nothing is pushed, but its upload state still goes.
	w, upload := d.sess, member && d.sess.AlcoveID != ""
	w.AlcoveID = d.id
	if lost := c.sess.Drop(ctx, w, upload); lost > 0 {
		c.logf("warn", "%d session events of workspace %s were not uploaded before it was deleted", lost, d.id)
	}
}

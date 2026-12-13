// Command cloister-sidecar is the Alcove side of the organization features
// (Dovetail SPEC section 5, Cloister API v1): joining an org with WeCom,
// the org_token, the policy snapshot Alcove enforces, the device event
// stream, this device's bot instance and the bot turns Cloister sends it,
// which it runs through the daily sidecar over the org link (daily-org/1).
// It speaks Alcove host extension protocol v1 on stdio.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"time"

	alcove "github.com/yiyiSmallti/precinct-dovetail/sdk/alcove-plugin-go"

	"github.com/yiyiSmallti/precinct-dovetail/plugins/alcove/cloister/internal/core"
	"github.com/yiyiSmallti/precinct-dovetail/plugins/alcove/cloister/internal/orglink"
)

// Name is the package name Alcove checks against ready.
const Name = "@precinct/cloister"

// version is set at build time (-ldflags "-X main.version=...").
var version = "0.1.0-dev"

type plugin struct {
	alcove.Base
	c *core.Core
}

// dataDir is Alcove's data directory: ALCOVE_DATA_DIR, else
// %LOCALAPPDATA%\Alcove on Windows, ~/Library/Application Support/Alcove on
// macOS, $XDG_DATA_HOME/alcove (default ~/.local/share/alcove) elsewhere.
// The daily sidecar resolves it the same way.
func dataDir() (string, error) {
	if d := os.Getenv("ALCOVE_DATA_DIR"); d != "" {
		return d, nil
	}
	home, _ := os.UserHomeDir()
	switch runtime.GOOS {
	case "windows":
		d := os.Getenv("LOCALAPPDATA")
		if d == "" {
			return "", errors.New("LOCALAPPDATA is not set")
		}
		return filepath.Join(d, "Alcove"), nil
	case "darwin":
		return filepath.Join(home, "Library", "Application Support", "Alcove"), nil
	}
	if d := os.Getenv("XDG_DATA_HOME"); d != "" {
		return filepath.Join(d, "alcove"), nil
	}
	return filepath.Join(home, ".local", "share", "alcove"), nil
}

func (p *plugin) Ready(ctx context.Context, hello alcove.Hello, ah *alcove.Host) (alcove.Ready, error) {
	if !hello.Has("settings_page") {
		return alcove.Ready{}, errors.New("the cloister plugin needs the settings_page capability")
	}
	dir, err := dataDir()
	if err != nil {
		return alcove.Ready{}, err
	}
	// Test knobs (Go durations): PRECINCT_CLOISTER_PENDING_POLL,
	// PRECINCT_CLOISTER_TURN_TIMEOUT, PRECINCT_CLOISTER_LEASE_RENEW.
	pending, _ := time.ParseDuration(os.Getenv("PRECINCT_CLOISTER_PENDING_POLL"))
	turn, _ := time.ParseDuration(os.Getenv("PRECINCT_CLOISTER_TURN_TIMEOUT"))
	renew, _ := time.ParseDuration(os.Getenv("PRECINCT_CLOISTER_LEASE_RENEW"))
	// PRECINCT_CLOISTER_SESSION_PACE / _PROBE / _RETRY: the session
	// uploader's pauses (tests).
	sessPace, _ := time.ParseDuration(os.Getenv("PRECINCT_CLOISTER_SESSION_PACE"))
	sessProbe, _ := time.ParseDuration(os.Getenv("PRECINCT_CLOISTER_SESSION_PROBE"))
	sessRetry, _ := time.ParseDuration(os.Getenv("PRECINCT_CLOISTER_SESSION_RETRY"))
	c, err := core.New(core.Config{
		DataDir:     filepath.Join(dir, "cloister"),
		LinkFile:    filepath.Join(dir, "bot-org", orglink.FileName),
		Version:     version,
		Server:      os.Getenv("PRECINCT_CLOISTER_URL"),
		BotURL:      os.Getenv("PRECINCT_CLOISTER_BOT_URL"),
		SyncURL:     os.Getenv("PRECINCT_CLOISTER_SYNC_URL"),
		ProjectURL:  os.Getenv("PRECINCT_CLOISTER_PROJECT_URL"),
		PendingPoll: pending, TurnTimeout: turn, LeaseRenew: renew,
		OpenURL:       openURL,
		RenderOffice:  quireRenderer(dir),
		Panel:         hello.Has("task_source"),
		SessionExport: hello.Has("session_export"),
		SessionPace:   sessPace, SessionProbe: sessProbe, SessionRetry: sessRetry,
		MeshDeviceID: hello.DeviceID, MeshPublicKey: hello.DevicePublicKey,
		Mesh: hello.Has("mesh"),
	}, ah)
	if err != nil {
		return alcove.Ready{}, err
	}
	if !hello.Has("policy_write") {
		ah.Log("warn", "policy_write not granted: the org policy cannot be applied to Alcove")
	}
	p.c = c
	c.Start()
	if hello.Has("runtime_launch_hook") {
		// Host calls wait for the ready frame: register after answering.
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			if err := ah.RegisterLaunchHook(ctx); err != nil {
				ah.Log("error", "registering the launch hook: "+err.Error())
			}
		}()
	} else {
		ah.Log("warn", "runtime_launch_hook not granted: org workspaces cannot get the org gateway")
	}
	page, _ := json.Marshal(c.Page())
	project, _ := json.Marshal(c.ProjectPage())
	return alcove.Ready{Name: Name, Version: version, UIContributions: []json.RawMessage{page, project}}, nil
}

func (p *plugin) LaunchHook(ctx context.Context, lc alcove.LaunchContext) (alcove.LaunchResult, error) {
	if lc.WorkspaceID == "" {
		env, provider, claim := p.c.BotLaunchHook(ctx, lc.Plugin, lc.Profile, lc.Cwd)
		return alcove.LaunchResult{Env: env, ProfilePatch: []any{}, Provider: provider, Claim: claim}, nil
	}
	env, provider := p.c.LaunchHook(ctx, lc.WorkspaceID, lc.ModelLookup)
	return alcove.LaunchResult{Env: env, ProfilePatch: []any{}, Provider: provider}, nil
}

func (p *plugin) OnWorkspaceEvent(ev alcove.WorkspaceEvent) {
	p.c.WorkspaceEvent(ev.Kind, ev.Workspace)
}

// OnSessionChanged is onSessionChanged (session_export): a conversation
// of an org workspace grew.
func (p *plugin) OnSessionChanged(ev alcove.SessionChanged) {
	if p.c != nil {
		p.c.SessionChanged(ev)
	}
}

// OnCodeDelivery is onCodeDelivery (code_delivery): push a coding card's
// worktree to its organisation Issue's branch, or read the Issue's delivery.
func (p *plugin) OnCodeDelivery(ctx context.Context, req alcove.CodeDelivery) (any, error) {
	if p.c == nil {
		return nil, errors.New("cloister is not ready")
	}
	return p.c.CodeDelivery(ctx, req)
}

// OnSessionIdle is onSessionIdle for the local task sessions.
func (p *plugin) OnSessionIdle(ev alcove.SessionIdle) {
	if p.c != nil {
		p.c.SessionIdle(ev)
	}
}

// OnTaskEdit is a button on one of this plugin's panel rows (task_source):
// the local task offers (ADR 0008).
func (p *plugin) OnTaskEdit(id string, change map[string]any) alcove.TaskEditResult {
	accepted, reason := p.c.PanelTaskEdit(id, change)
	return alcove.TaskEditResult{Accepted: accepted, Reason: reason}
}

func (p *plugin) OnUIAction(ctx context.Context, a alcove.UIAction) error {
	return p.c.UIAction(ctx, a.ContributionID, a.Action, a.Payload)
}

func (p *plugin) OnDeepLink(ctx context.Context, url string) error {
	return p.c.DeepLink(ctx, url)
}

func (p *plugin) Shutdown(ctx context.Context) error {
	p.stop()
	return nil
}

func (p *plugin) stop() {
	if p.c != nil {
		p.c.Close()
		p.c = nil
	}
}

func main() {
	p := &plugin{}
	err := alcove.Serve(context.Background(), p)
	p.stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, "cloister-sidecar:", err)
		os.Exit(1)
	}
}

// openURL opens u in the default browser.
func openURL(u string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", u)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", u)
	default:
		cmd = exec.Command("xdg-open", u)
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	go cmd.Wait()
	return nil
}

// OnMeshMessage is mesh.message: this plugin on another of the member's
// devices (enroll.go).
func (p *plugin) OnMeshMessage(ctx context.Context, m alcove.MeshMessage) (any, error) {
	if p.c == nil {
		return nil, errors.New("cloister is not ready")
	}
	return p.c.MeshMessage(ctx, m.From, m.Payload)
}

func (p *plugin) BoardSession(ctx context.Context, server, device string) (string, error) {
	return p.c.BoardSession(ctx, server, device)
}

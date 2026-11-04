// Command daily-sidecar is the Alcove side of the personal daily bot
// (Dovetail SPEC section 5): a sidecar speaking Alcove host extension
// protocol v1 on stdio and the host end of the daily-tools host interface v1
// on a local pipe or socket. Alcove keeps it running for as long as Alcove
// runs.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	alcove "github.com/yiyiSmallti/precinct-dovetail/sdk/alcove-plugin-go"

	"github.com/yiyiSmallti/precinct-dovetail/plugins/alcove/daily/internal/host"
	"github.com/yiyiSmallti/precinct-dovetail/plugins/alcove/daily/internal/ipc"
)

// Name is the package name Alcove checks against ready.
const Name = "@precinct/daily"

// version is set at build time (-ldflags "-X main.version=...").
var version = "0.1.0-dev"

// Profile is the dsh profile the daily turn process runs.
const Profile = "daily"

type plugin struct {
	alcove.Base
	h       *host.Host
	cleanup func()
}

// botDir is the bot workspace: <Alcove data dir>/bot. The data dir follows
// Alcove: ALCOVE_DATA_DIR, else %LOCALAPPDATA%\Alcove on Windows,
// ~/Library/Application Support/Alcove on macOS, $XDG_DATA_HOME/alcove
// (default ~/.local/share/alcove) elsewhere.
func botDir() (string, error) {
	if d := os.Getenv("ALCOVE_DATA_DIR"); d != "" {
		return filepath.Join(d, "bot"), nil
	}
	home, _ := os.UserHomeDir()
	switch runtime.GOOS {
	case "windows":
		d := os.Getenv("LOCALAPPDATA")
		if d == "" {
			return "", errors.New("LOCALAPPDATA is not set")
		}
		return filepath.Join(d, "Alcove", "bot"), nil
	case "darwin":
		return filepath.Join(home, "Library", "Application Support", "Alcove", "bot"), nil
	}
	if d := os.Getenv("XDG_DATA_HOME"); d != "" {
		return filepath.Join(d, "alcove", "bot"), nil
	}
	return filepath.Join(home, ".local", "share", "alcove", "bot"), nil
}

func (p *plugin) Ready(ctx context.Context, hello alcove.Hello, ah *alcove.Host) (alcove.Ready, error) {
	for _, c := range []string{"inbox", "background"} {
		if !hello.Has(c) {
			return alcove.Ready{}, fmt.Errorf("the daily bot needs the %s capability", c)
		}
	}
	dir, err := botDir()
	if err != nil {
		return alcove.Ready{}, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return alcove.Ready{}, err
	}
	ln, endpoint, cleanup, err := ipc.Listen()
	if err != nil {
		return alcove.Ready{}, fmt.Errorf("daily-tools endpoint: %w", err)
	}
	// The org link for the cloister plugin (host/org.go).
	orgLn, orgEndpoint, orgCleanup, err := ipc.Listen()
	if err != nil {
		cleanup()
		return alcove.Ready{}, fmt.Errorf("org link endpoint: %w", err)
	}
	both := func() { cleanup(); orgCleanup() }
	// PRECINCT_DAILY_IDLE_AFTER (a Go duration) shortens the idle wait for
	// end-to-end runs.
	idle, _ := time.ParseDuration(os.Getenv("PRECINCT_DAILY_IDLE_AFTER"))
	tidyIdle, _ := time.ParseDuration(os.Getenv("PRECINCT_DAILY_TIDY_IDLE"))
	cfg := host.Config{
		BotDir: dir, Listener: ln, Endpoint: endpoint, Version: version, IdleAfter: idle, TidyIdle: tidyIdle,
		OrgListener: orgLn, OrgEndpoint: orgEndpoint,
		Launch: func(ctx context.Context, env map[string]string) error {
			_, err := ah.EnsureRuntime(ctx, Profile, dir, env)
			return err
		},
		Post: func(ctx context.Context, it host.Item) error {
			item := alcove.InboxItem{ID: it.ID, Kind: "message", Text: it.Text}
			if !it.TS.IsZero() {
				item.TS = it.TS.UTC().Format(time.RFC3339)
			}
			if it.Title != "" || len(it.Actions) > 0 {
				card := &alcove.Card{Title: it.Title, Body: it.Text, Actions: []alcove.CardAction{}}
				for _, b := range it.Actions {
					card.Actions = append(card.Actions, alcove.CardAction{ID: b.ID, Label: b.Label, Style: b.Style})
				}
				item.Kind, item.Text, item.Card = "card", "", card
			}
			return ah.InboxPost(ctx, item)
		},
		Log: ah.Log,
		Changed: func(v host.View) {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			for _, page := range append(pages(v), introFor(v)) {
				if err := ah.UIUpdate(ctx, page["id"].(string), page); err != nil {
					ah.Log("warn", fmt.Sprintf("updating page %s: %v", page["id"], err))
				}
			}
		},
	}
	// Work that needs files or commands runs in a workspace the person
	// picks (older Alcoves cannot ask: the engine keeps such work in-process).
	if hello.Has("workspace_task") {
		cfg.StartTask = func(ctx context.Context, req host.TaskRequest) (host.TaskStart, error) {
			res, err := ah.TaskStart(ctx, alcove.TaskRequest{ID: req.ID, Title: req.Title, Prompt: req.Prompt, Detail: req.Detail})
			if err != nil || !res.Accepted {
				return host.TaskStart{Reason: res.Reason}, err
			}
			out := host.TaskStart{Accepted: true, Workspace: res.WorkspaceID, Session: res.SessionID}
			if ws, err := ah.WorkspaceList(ctx); err == nil {
				for _, w := range ws {
					if w.ID == res.WorkspaceID {
						out.Name = w.Name
					}
				}
			}
			return out, nil
		}
		cfg.PromptTask = func(ctx context.Context, ws, sid, text string) error {
			_, err := ah.SessionPrompt(ctx, ws, sid, text)
			return err
		}
		cfg.CancelTask = func(ctx context.Context, ws, sid string) error {
			_, err := ah.SessionCancel(ctx, ws, sid)
			return err
		}
	}
	h, err := host.New(cfg)
	if err != nil {
		both()
		return alcove.Ready{}, err
	}
	p.h, p.cleanup = h, both
	h.Start()
	v := h.View()
	var ui []json.RawMessage
	for _, c := range append(pages(v), introFor(v)) {
		b, _ := json.Marshal(c)
		ui = append(ui, b)
	}
	return alcove.Ready{Name: Name, Version: version, UIContributions: ui}, nil
}

func (p *plugin) OnInboxInput(ctx context.Context, in alcove.InboxInput) error {
	ts, _ := time.Parse(time.RFC3339Nano, in.TS)
	return p.h.Input(in.ID, in.Text, ts)
}

func (p *plugin) OnUIAction(ctx context.Context, a alcove.UIAction) error {
	switch a.ContributionID {
	case "reminders":
		if id, ok := strings.CutPrefix(a.Action, "cancel:"); ok {
			return p.h.RemoveSchedule(id)
		}
		if id, ok := strings.CutPrefix(a.Action, "unsnooze:"); ok {
			return p.h.CancelSnooze(id)
		}
		if a.Action == "briefing" {
			var q struct {
				Values struct {
					On   bool   `json:"on"`
					Time string `json:"time"`
				} `json:"values"`
			}
			if err := json.Unmarshal(a.Payload, &q); err != nil {
				return err
			}
			return p.h.SetBriefing(q.Values.On, q.Values.Time)
		}
		return fmt.Errorf("unknown action %q", a.Action)
	case "memory":
		if id, ok := strings.CutPrefix(a.Action, "forget:"); ok {
			return p.h.Forget(id)
		}
		if id, ok := strings.CutPrefix(a.Action, "undo:"); ok {
			return p.h.UndoTidy(id)
		}
		if a.Action == "tidy" {
			var q struct {
				Values struct {
					Memory bool `json:"memory"`
					Skills bool `json:"skills"`
				} `json:"values"`
			}
			if err := json.Unmarshal(a.Payload, &q); err != nil {
				return err
			}
			return p.h.SetTidy(q.Values.Memory, q.Values.Skills)
		}
		return fmt.Errorf("unknown action %q", a.Action)
	case "todos":
		if a.Action == "add" {
			var q struct {
				Values struct {
					Text string `json:"text"`
				} `json:"values"`
			}
			if err := json.Unmarshal(a.Payload, &q); err != nil {
				return err
			}
			return p.h.AddTodo(q.Values.Text)
		}
		verb, id, _ := strings.Cut(a.Action, ":")
		switch verb {
		case "done", "reopen":
			return p.h.TodoDone(id, verb == "done")
		case "remove":
			return p.h.RemoveTodo(id)
		}
		return fmt.Errorf("unknown action %q", a.Action)
	case "persona":
		if a.Action == "default" {
			return p.h.SetSoul(host.DefaultSoul)
		}
		var q struct {
			Values struct {
				host.Persona
				Soul *string `json:"soul"`
			} `json:"values"`
		}
		if err := json.Unmarshal(a.Payload, &q); err != nil {
			return err
		}
		if q.Values.Soul != nil {
			if err := p.h.SetSoul(*q.Values.Soul); err != nil {
				return err
			}
		}
		return p.h.SetPersona(q.Values.Persona)
	case "skills":
		var q struct {
			Values struct {
				Name string `json:"name"`
				When string `json:"when"`
				How  string `json:"how"`
				Path string `json:"path"`
			} `json:"values"`
		}
		if err := json.Unmarshal(a.Payload, &q); err != nil {
			return err
		}
		switch a.Action {
		case "create":
			return p.h.CreateSkill(q.Values.Name, q.Values.When, q.Values.How)
		case "import":
			return p.h.ImportSkill(q.Values.Path)
		}
		if name, ok := strings.CutPrefix(a.Action, "delete:"); ok {
			return p.h.RemoveSkill(name)
		}
		if verb, id, ok := strings.Cut(a.Action, ":"); ok && (verb == "take" || verb == "decline") {
			it, err := p.h.AnswerProposal(id, verb)
			if err == nil {
				p.h.Repost(it)
			}
			return err
		}
		return fmt.Errorf("unknown action %q", a.Action)
	case "channels":
		switch a.Action {
		case "lark":
			var q struct {
				Values struct {
					On     bool   `json:"on"`
					Mirror bool   `json:"mirror"`
					CLI    string `json:"cli"`
				} `json:"values"`
			}
			if err := json.Unmarshal(a.Payload, &q); err != nil {
				return err
			}
			return p.h.SetLark(q.Values.On, q.Values.CLI, q.Values.Mirror)
		case "unbind":
			return p.h.UnbindLark()
		}
		return fmt.Errorf("unknown action %q", a.Action)
	}
	return p.h.Action(a.ContributionID, a.Action)
}

func (p *plugin) OnSessionIdle(ev alcove.SessionIdle) {
	if p.h != nil {
		p.h.SessionIdle(ev.SessionID, ev.Text, ev.Error)
	}
}

func (p *plugin) Shutdown(ctx context.Context) error {
	p.stop()
	return nil
}

func (p *plugin) stop() {
	if p.h != nil {
		p.h.Close()
		p.cleanup()
		p.h = nil
	}
}

func main() {
	p := &plugin{}
	err := alcove.Serve(context.Background(), p)
	p.stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, "daily-sidecar:", err)
		os.Exit(1)
	}
}

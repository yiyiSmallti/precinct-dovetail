// Command daily-sidecar is the Alcove side of the personal daily bot
// (Dovetail SPEC section 5): a sidecar speaking Alcove host extension
// protocol v1 on stdio and the host end of the daily-tools host interface v1
// on a local pipe or socket. Alcove keeps it running for as long as Alcove
// runs.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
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
	h, err := host.New(host.Config{
		BotDir: dir, Listener: ln, Endpoint: endpoint, Version: version, IdleAfter: idle,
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
	})
	if err != nil {
		both()
		return alcove.Ready{}, err
	}
	p.h, p.cleanup = h, both
	h.Start()
	return alcove.Ready{Name: Name, Version: version}, nil
}

func (p *plugin) OnInboxInput(ctx context.Context, in alcove.InboxInput) error {
	ts, _ := time.Parse(time.RFC3339Nano, in.TS)
	return p.h.Input(in.ID, in.Text, ts)
}

func (p *plugin) OnUIAction(ctx context.Context, a alcove.UIAction) error {
	return p.h.Action(a.ContributionID, a.Action)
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

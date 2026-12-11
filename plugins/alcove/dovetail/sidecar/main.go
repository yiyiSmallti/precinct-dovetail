// Command dovetail-sidecar is the Dovetail plugin market inside Alcove
// (Dovetail SPEC section 5): a sidecar speaking Alcove host extension
// protocol v1 on stdio. It reads a signed index (a URL or, for offline
// import, a local mirror folder), shows what can be installed or updated on
// its settings page, and downloads a package when the user asks. Alcove
// does the rest through plugins.install: it checks the signature with its
// own keys and the user confirms every install or update there.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"time"

	alcove "github.com/yiyiSmallti/precinct-dovetail/sdk/alcove-plugin-go"
)

// Name is the package name Alcove checks against ready.
const Name = "@precinct/dovetail"

// version is set at build time (-ldflags "-X main.version=...").
var version = "0.1.0-dev"

// defaultIndex is where the market looks until the user sets an index;
// release builds may set it (-ldflags "-X main.defaultIndex=..."). Empty
// asks the user for one.
var defaultIndex = ""

// Contribution ids.
const (
	pageID = "market"
	navID  = "market-nav"
)

type plugin struct {
	alcove.Base
	m *market
}

func (p *plugin) Ready(ctx context.Context, hello alcove.Hello, h *alcove.Host) (alcove.Ready, error) {
	if !hello.Has("plugin_install") {
		return alcove.Ready{}, fmt.Errorf("the market needs the plugin_install capability")
	}
	p.m = newMarket(h, hello)
	page, _ := json.Marshal(p.m.page())
	nav, _ := json.Marshal(p.m.nav())
	// Host calls wait for the ready frame: load the index once it is sent.
	go p.m.refresh(context.Background())
	go p.m.watch(context.Background(), refreshEvery)
	return alcove.Ready{Name: Name, Version: version, UIContributions: []json.RawMessage{nav, page}}, nil
}

func (p *plugin) OnUIAction(ctx context.Context, a alcove.UIAction) error {
	if a.ContributionID != pageID {
		return fmt.Errorf("unknown contribution %q", a.ContributionID)
	}
	return p.m.action(a.Action, a.Payload)
}

func main() {
	// Index and package downloads; a stalled mirror must not hang an
	// install forever.
	http.DefaultClient.Timeout = 5 * time.Minute
	if err := alcove.Serve(context.Background(), &plugin{}); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

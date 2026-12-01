package main

import (
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"
	"time"

	alcove "github.com/yiyiSmallti/precinct-dovetail/sdk/alcove-plugin-go"
	"github.com/yiyiSmallti/precinct-dovetail/sdk/alcove-plugin-go/jsonrpc"
)

// The handshake over the real protocol: ready names the package and brings
// the settings page; it needs no conversation view (inbox), and without the
// settings page it refuses to start.
func TestHandshake(t *testing.T) {
	t.Setenv("ALCOVE_DATA_DIR", t.TempDir())
	t.Setenv("PRECINCT_CLOISTER_URL", "https://cloister.example.com")
	for _, tc := range []struct {
		caps []string
		ok   bool
	}{{[]string{"settings_page", "policy_write", "deep_link", "background"}, true}, {[]string{"inbox"}, false}} {
		toSide, fromAlcove := io.Pipe()
		fromSide, toAlcove := io.Pipe()
		p := &plugin{}
		go alcove.ServeStream(context.Background(), toSide, toAlcove, p)
		conn := jsonrpc.New(fromSide, fromAlcove, jsonrpc.HandlerFuncs{
			OnRequest: func(ctx context.Context, method string, raw json.RawMessage) (any, error) {
				return map[string]any{}, nil
			},
			OnNotify: func(string, json.RawMessage) {},
		})
		go conn.Serve(context.Background())
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		var ready alcove.Ready
		err := conn.Call(ctx, "hello", alcove.Hello{Protocol: 1, AlcoveVersion: "0.1.0", GrantedCaps: tc.caps}, &ready)
		cancel()
		if !tc.ok {
			if err == nil {
				t.Fatal("started without the settings page")
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if ready.Name != Name || len(ready.UIContributions) != 2 || !strings.Contains(string(ready.UIContributions[0]), `"settings_page"`) ||
			!strings.Contains(string(ready.UIContributions[0]), "cloister.example.com") {
			t.Fatalf("ready: %+v %s", ready, ready.UIContributions)
		}
		ctx, cancel = context.WithTimeout(context.Background(), 5*time.Second)
		if err := conn.Call(ctx, "shutdown", struct{}{}, nil); err != nil {
			t.Fatal(err)
		}
		cancel()
		fromAlcove.Close()
	}
}

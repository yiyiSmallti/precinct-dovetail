package alcoveplugin

import (
	"context"
	"io"
	"sync"
	"testing"
	"time"

	"github.com/yiyiSmallti/precinct-dovetail/sdk/alcove-plugin-go/jsonrpc"
	"pgregory.net/rapid"
)

// Property tests generalising fixed bugs; see docs/property-tests.md for the
// inventory (fix ids in brackets).

type slowReady struct {
	Base
	delay time.Duration
}

func (p slowReady) Ready(context.Context, Hello, *Host) (Ready, error) {
	time.Sleep(p.delay)
	return Ready{Name: "p", Version: "1"}, nil
}
func (slowReady) OnDeepLink(context.Context, string) error   { return nil }
func (slowReady) OnUIAction(context.Context, UIAction) error { return nil }

// [B20] Requests Alcove sends right behind hello (before, while or just
// after the sidecar handles it, in any order and number) are all answered
// once the handshake is done, never refused as "hello not received".
func TestProp_RequestsBehindHelloWaitForHandshake(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		delay := time.Duration(rapid.IntRange(0, 2000).Draw(t, "readyDelayUs")) * time.Microsecond
		methods := rapid.SliceOfN(rapid.SampledFrom([]string{"launchHook", "onTaskEdit", "onDeepLink", "onUiAction", "onWorkspaceEvent"}), 1, 6).Draw(t, "next")
		gap := time.Duration(rapid.IntRange(0, 1500).Draw(t, "gapUs")) * time.Microsecond
		ar, sw := io.Pipe() // Alcove reads what the sidecar writes
		sr, aw := io.Pipe()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		go ServeStream(ctx, sr, sw, slowReady{delay: delay})
		alcove := jsonrpc.New(ar, aw, nil)
		go alcove.Serve(ctx)
		defer func() { aw.Close(); sw.Close() }()
		cctx, ccancel := context.WithTimeout(ctx, 5*time.Second)
		defer ccancel()
		errs := make([]error, len(methods)+1)
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[0] = alcove.Call(cctx, "hello", Hello{Protocol: Protocol}, nil)
		}()
		time.Sleep(gap)
		for i, m := range methods {
			wg.Add(1)
			go func(i int, m string) {
				defer wg.Done()
				params := map[string]any{"id": "x", "url": "alcove://x", "change": map[string]any{}, "workspaceId": "w", "type": "opened"}
				errs[i+1] = alcove.Call(cctx, m, params, nil)
			}(i, m)
		}
		wg.Wait()
		for i, err := range errs {
			if err != nil {
				name := "hello"
				if i > 0 {
					name = methods[i-1]
				}
				t.Fatalf("%s (ready took %v, sent %v after hello): %v", name, delay, gap, err)
			}
		}
	})
}

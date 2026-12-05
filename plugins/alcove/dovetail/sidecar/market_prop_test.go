package main

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"io"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yiyiSmallti/precinct-dovetail/registry/index"
	"github.com/yiyiSmallti/precinct-dovetail/registry/pkgfile"
	"github.com/yiyiSmallti/precinct-dovetail/registry/signing"
	alcove "github.com/yiyiSmallti/precinct-dovetail/sdk/alcove-plugin-go"
	"github.com/yiyiSmallti/precinct-dovetail/sdk/alcove-plugin-go/jsonrpc"
	"pgregory.net/rapid"
)

// Property tests generalising fixed bugs; see docs/property-tests.md for the
// inventory (fix ids in brackets).

// fakeMarketAlcove answers the host calls the market makes. The index
// location in settings is whatever loc holds when settings.read arrives;
// the n-th settings.read is held up delays[n] after reading it.
type fakeMarketAlcove struct {
	loc    atomic.Value // string
	key    string
	delays []time.Duration
	reads  atomic.Int32 // settings.read calls
	mu     sync.Mutex
}

func (a *fakeMarketAlcove) Request(_ context.Context, method string, _ json.RawMessage) (any, error) {
	switch method {
	case "plugins.list":
		return []alcove.InstalledPlugin{}, nil
	case "settings.read":
		// The address is read, then this refresh is held up for its delay
		// (the n-th read is the n-th refresh: saves wait for it).
		loc := a.loc.Load().(string)
		i := int(a.reads.Add(1)) - 1
		a.mu.Lock()
		d := time.Duration(0)
		if i < len(a.delays) {
			d = a.delays[i]
		}
		a.mu.Unlock()
		time.Sleep(d)
		return map[string]any{"value": map[string]string{"index": loc}}, nil
	case "plugins.trustedKeys":
		return map[string]any{"keys": []string{a.key}}, nil
	case "ui.update":
		return struct{}{}, nil
	}
	return nil, jsonrpc.Errorf(jsonrpc.CodeMethodNotFound, "%s", method)
}

func (a *fakeMarketAlcove) Notify(string, json.RawMessage) {}

type hostGrab struct {
	alcove.Base
	got chan *alcove.Host
}

func (p hostGrab) Ready(_ context.Context, _ alcove.Hello, h *alcove.Host) (alcove.Ready, error) {
	p.got <- h
	return alcove.Ready{Name: Name, Version: "0"}, nil
}

// signedIndexDir writes a signed index listing one plugin, name.
func signedIndexDir(t *testing.T, priv ed25519.PrivateKey, name string) string {
	dir := t.TempDir()
	ix := &index.Index{}
	if err := ix.Add(&pkgfile.Manifest{Name: name, Version: "1.0.0"}, index.Version{Version: "1.0.0", SHA256: "00", URL: "packages/" + name + ".tgz", SigURL: "packages/" + name + ".tgz.sig"}); err != nil {
		t.Fatal(err)
	}
	if err := ix.Sign(priv, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := ix.Save(dir); err != nil {
		t.Fatal(err)
	}
	return dir
}

// [B21 B22] However quickly the user switches the index address and
// however the refreshes' answers overtake each other, once they are done
// the market shows the last saved address: its verified catalog when it
// loads, and no catalog at all (nothing to install from an older source)
// when it does not.
func TestProp_MarketShowsLatestIndexAddress(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(nil)
	locs := map[string]string{
		"A":   signedIndexDir(t, priv, "pa"),
		"B":   signedIndexDir(t, priv, "pb"),
		"bad": filepath.Join(t.TempDir(), "missing"),
	}
	want := map[string]string{"A": "pa", "B": "pb"}
	fa := &fakeMarketAlcove{key: signing.EncodePublic(pub)}
	fa.loc.Store(locs["A"])
	ar, sw := io.Pipe()
	sr, aw := io.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() { cancel(); aw.Close(); sw.Close() })
	got := make(chan *alcove.Host, 1)
	go alcove.ServeStream(ctx, sr, sw, hostGrab{got: got})
	conn := jsonrpc.New(ar, aw, fa)
	go conn.Serve(ctx)
	if err := conn.Call(ctx, "hello", alcove.Hello{Protocol: alcove.Protocol, AlcoveVersion: "1.0.0", GrantedCaps: []string{"plugin_install"}}, nil); err != nil {
		t.Fatal(err)
	}
	h := <-got
	rapid.Check(t, func(t *rapid.T) {
		m := newMarket(h, alcove.Hello{AlcoveVersion: "1.0.0"})
		seq := rapid.SliceOfN(rapid.SampledFrom([]string{"A", "B", "bad"}), 1, 4).Draw(t, "addresses")
		delays := rapid.SliceOfN(rapid.SampledFrom([]int{0, 5}), len(seq), len(seq)).Draw(t, "readDelayMs")
		fa.mu.Lock()
		fa.delays = fa.delays[:0]
		for _, d := range delays {
			fa.delays = append(fa.delays, time.Duration(d)*time.Millisecond)
		}
		fa.mu.Unlock()
		// Between two saves the earlier refresh may be done (a plain switch)
		// or still running (a quick second save).
		waitDone := rapid.SliceOfN(rapid.Bool(), len(seq), len(seq)).Draw(t, "waitForRefresh")
		fa.reads.Store(0)
		var wg sync.WaitGroup
		for i, l := range seq {
			fa.loc.Store(locs[l])
			wg.Add(1)
			go func() { defer wg.Done(); m.refresh(context.Background()) }()
			if waitDone[i] {
				wg.Wait()
				continue
			}
			// The next save comes once this refresh has read its address.
			for end := time.Now().Add(time.Second); fa.reads.Load() < int32(i+1) && time.Now().Before(end); {
				time.Sleep(20 * time.Microsecond)
			}
		}
		wg.Wait()
		last := seq[len(seq)-1]
		m.mu.Lock()
		defer m.mu.Unlock()
		if m.loc != locs[last] {
			t.Fatalf("addresses %v: market on %s, want %s (the last saved)", seq, m.loc, locs[last])
		}
		if last == "bad" {
			if m.ix != nil || m.src != nil || m.err == "" {
				t.Fatalf("addresses %v: last address failed but the market still lists %v from %v (err %q)", seq, m.ix != nil, m.src != nil, m.err)
			}
			return
		}
		if m.ix == nil || len(m.ix.Plugins) != 1 || m.ix.Plugins[0].Name != want[last] || m.err != "" {
			t.Fatalf("addresses %v: catalog %+v err %q, want %s", seq, m.ix, m.err, want[last])
		}
	})
}

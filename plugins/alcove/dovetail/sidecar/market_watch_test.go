package main

import (
	"context"
	"crypto/ed25519"
	"io"
	"testing"
	"time"

	"github.com/yiyiSmallti/precinct-dovetail/registry/index"
	"github.com/yiyiSmallti/precinct-dovetail/registry/pkgfile"
	"github.com/yiyiSmallti/precinct-dovetail/registry/signing"
	alcove "github.com/yiyiSmallti/precinct-dovetail/sdk/alcove-plugin-go"
	"github.com/yiyiSmallti/precinct-dovetail/sdk/alcove-plugin-go/jsonrpc"
)

// A version published while Alcove runs shows up on its own: the market
// reads the index again every interval, without a restart or 刷新.
func TestMarketWatchSeesNewVersion(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(nil)
	dir := signedIndexDir(t, priv, "pa")
	fa := &fakeMarketAlcove{key: signing.EncodePublic(pub)}
	fa.loc.Store(dir)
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
	m := newMarket(<-got, alcove.Hello{AlcoveVersion: "1.0.0"})
	m.refresh(ctx)
	versions := func() []string {
		m.mu.Lock()
		defer m.mu.Unlock()
		if m.ix == nil || len(m.ix.Plugins) == 0 {
			return nil
		}
		var out []string
		for _, v := range m.ix.Plugins[0].Versions {
			out = append(out, v.Version)
		}
		return out
	}
	if v := versions(); len(v) != 1 {
		t.Fatalf("first read: %v", v)
	}
	go m.watch(ctx, 20*time.Millisecond)

	// Publish 1.1.0 into the same index.
	ix, err := index.LoadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := ix.Add(&pkgfile.Manifest{Name: "pa", Version: "1.1.0"}, index.Version{Version: "1.1.0", SHA256: "01", URL: "packages/pa-1.1.0.tgz", SigURL: "packages/pa-1.1.0.tgz.sig"}); err != nil {
		t.Fatal(err)
	}
	if err := ix.Sign(priv, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := ix.Save(dir); err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(5 * time.Second); len(versions()) != 2; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("the new version never showed: %v", versions())
		}
	}

	// It stops with its context.
	cancel()
}

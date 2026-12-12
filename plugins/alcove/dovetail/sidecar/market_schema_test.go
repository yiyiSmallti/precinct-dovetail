package main

// The schema gate as the user sees it: a current index loads, and an index
// written by a newer Dovetail is reported as "update the plugin", not as an
// opaque signature/schema number (the 0.1.2 sidecar's "unsupported index
// schemaVersion 2" is what started the market deadlock).

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/yiyiSmallti/precinct-dovetail/registry/index"
	"github.com/yiyiSmallti/precinct-dovetail/registry/signing"
	alcove "github.com/yiyiSmallti/precinct-dovetail/sdk/alcove-plugin-go"
	"github.com/yiyiSmallti/precinct-dovetail/sdk/alcove-plugin-go/jsonrpc"
)

// connectedMarket returns a market wired to a fake Alcove whose saved index
// address is loc, trusting pub.
func connectedMarket(t *testing.T, pub ed25519.PublicKey, loc string) *market {
	t.Helper()
	fa := &fakeMarketAlcove{key: signing.EncodePublic(pub)}
	fa.loc.Store(loc)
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
	return newMarket(<-got, alcove.Hello{AlcoveVersion: "1.0.0"})
}

// TestMarketLoadsCurrentSchema: the sidecar this build ships (schemaVersion 2)
// loads a schemaVersion-2 index and lists its plugins.
func TestMarketLoadsCurrentSchema(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(nil)
	loc := signedIndexDir(t, priv, "pa")
	m := connectedMarket(t, pub, loc)
	_, _, ix, _, _, err := m.load(context.Background())
	if err != nil {
		t.Fatalf("current schema index failed to load: %v", err)
	}
	if ix == nil || ix.SchemaVersion != index.SchemaVersion {
		t.Fatalf("loaded schemaVersion %v, want %d", ix, index.SchemaVersion)
	}
	if len(ix.Plugins) != 1 || ix.Plugins[0].Name != "pa" {
		t.Fatalf("catalog %+v, want pa", ix.Plugins)
	}
}

// TestMarketReportsOutdatedForNewerSchema: an index with a higher
// schemaVersion than this build supports is reported in words the user can act
// on. The signature is never checked: the version gate comes first.
func TestMarketReportsOutdatedForNewerSchema(t *testing.T) {
	pub, _, _ := ed25519.GenerateKey(nil)
	loc := futureSchemaIndexDir(t, index.SchemaVersion+1)
	m := connectedMarket(t, pub, loc)
	_, _, _, _, _, err := m.load(context.Background())
	if err == nil {
		t.Fatal("a newer schema index loaded without error")
	}
	if !strings.Contains(err.Error(), "市场插件版本太旧") {
		t.Fatalf("error is not user-readable: %v", err)
	}
	if !strings.Contains(err.Error(), "更新 Alcove") {
		t.Fatalf("error does not say to update Alcove: %v", err)
	}
	if !strings.Contains(err.Error(), "Dovetail 随 Alcove 一起更新") {
		t.Fatalf("error does not explain Dovetail ships with Alcove: %v", err)
	}
	if strings.Contains(err.Error(), "更新 Dovetail") {
		t.Fatalf("error still tells the user to update Dovetail alone: %v", err)
	}
}

// futureSchemaIndexDir writes index.json at a schemaVersion this build does not
// know. Nothing reads its signature: Verify rejects the version first.
func futureSchemaIndexDir(t *testing.T, sv int) string {
	t.Helper()
	dir := t.TempDir()
	doc := map[string]any{
		"schemaVersion": sv,
		"plugins":       []any{},
		"signedAt":      "2026-12-10T00:00:00Z",
		"keyId":         "0000000000000000",
		"signature":     "",
	}
	b, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, index.FileName), append(b, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

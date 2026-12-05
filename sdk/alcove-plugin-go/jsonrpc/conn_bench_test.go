package jsonrpc

import (
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"
)

// pair connects two endpoints over in-memory pipes; the second serves h.
func benchPair(b *testing.B, h Handler) *Conn {
	b.Helper()
	ar, bw := io.Pipe()
	br, aw := io.Pipe()
	client, server := New(ar, aw, nil), New(br, bw, h)
	ctx, cancel := context.WithCancel(context.Background())
	go client.Serve(ctx)
	go server.Serve(ctx)
	b.Cleanup(func() { cancel(); aw.Close(); bw.Close() })
	return client
}

var benchEcho = HandlerFuncs{OnRequest: func(_ context.Context, _ string, params json.RawMessage) (any, error) { return params, nil }}

// One request and its answer between a sidecar and its host, as every host call makes.
func BenchmarkCallSmall(b *testing.B) {
	c := benchPair(b, benchEcho)
	params := map[string]any{"profile": "daily", "cwd": "/tmp/work", "env": map[string]string{"A": "1"}}
	var out map[string]any
	b.ReportAllocs()
	for b.Loop() {
		if err := c.Call(context.Background(), "runtime.ensure", params, &out); err != nil {
			b.Fatal(err)
		}
	}
}

// A call carrying a page of text, as source.deliver and panel pushes do.
func BenchmarkCallLarge(b *testing.B) {
	c := benchPair(b, benchEcho)
	params := map[string]any{"text": strings.Repeat("消息正文 message body ", 4000)}
	var out map[string]any
	b.ReportAllocs()
	for b.Loop() {
		if err := c.Call(context.Background(), "source.deliver", params, &out); err != nil {
			b.Fatal(err)
		}
	}
}

// Calls made at once from many goroutines, as a sidecar's background loops do.
func BenchmarkCallParallel(b *testing.B) {
	c := benchPair(b, benchEcho)
	params := map[string]any{"id": "x", "kind": "message", "text": "hello"}
	b.ReportAllocs()
	b.RunParallel(func(pb *testing.PB) {
		var out map[string]any
		for pb.Next() {
			if err := c.Call(context.Background(), "inbox.post", params, &out); err != nil {
				b.Error(err)
				return
			}
		}
	})
}

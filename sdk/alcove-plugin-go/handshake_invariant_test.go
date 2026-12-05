package alcoveplugin

// 不变量（握手，plugin.go:233-262、host.go:11）：
//  SDK-H1 线上顺序：插件发出的第一个"主机调用"请求帧，一定在 hello 的响应帧之后
//         （Ready 里立刻起 goroutine 调主机也一样）。重复 200 次，-race。
//  SDK-H2 protocol ≠ 1 的 hello 得到 CodeInvalidParams，不调用 Ready；此后的普通请求
//         不会被处理（握手未完成）。
//  SDK-H3 hello 之前到达的请求不会被拒绝，而是等握手完成后才进入处理器，且能拿到结果。

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yiyiSmallti/precinct-dovetail/sdk/alcove-plugin-go/jsonrpc"
)

type hsPlugin struct {
	Base
	readyCalls atomic.Int32
	launches   atomic.Int32
	callHost   bool
}

func (p *hsPlugin) Ready(ctx context.Context, h Hello, host *Host) (Ready, error) {
	p.readyCalls.Add(1)
	if p.callHost {
		go host.UIRegister(ctx, map[string]any{"id": "x"})
	}
	return Ready{Name: "t", Version: "1.0.0"}, nil
}

func (p *hsPlugin) LaunchHook(ctx context.Context, lc LaunchContext) (LaunchResult, error) {
	p.launches.Add(1)
	return LaunchResult{Env: map[string]string{"WS": lc.WorkspaceID}}, nil
}

type wire struct {
	toPlugin *io.PipeWriter
	lines    chan map[string]json.RawMessage
	stop     func()
}

func start(t *testing.T, p Plugin) *wire {
	pr, pw := io.Pipe() // host -> plugin
	hr, hw := io.Pipe() // plugin -> host
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { ServeStream(ctx, pr, hw, p); close(done) }()
	lines := make(chan map[string]json.RawMessage, 100)
	go func() {
		sc := bufio.NewScanner(hr)
		for sc.Scan() {
			var m map[string]json.RawMessage
			json.Unmarshal(sc.Bytes(), &m)
			lines <- m
		}
		close(lines)
	}()
	return &wire{toPlugin: pw, lines: lines, stop: func() { cancel(); pw.Close(); hw.Close(); <-done }}
}

func (w *wire) send(s string) { w.toPlugin.Write([]byte(s + "\n")) }

func (w *wire) next(t *testing.T, d time.Duration) map[string]json.RawMessage {
	select {
	case m, ok := <-w.lines:
		if !ok {
			t.Fatal("stream closed")
		}
		return m
	case <-time.After(d):
		return nil
	}
}

func TestInvariantHostCallsFollowReady(t *testing.T) {
	for i := 0; i < 200; i++ {
		p := &hsPlugin{callHost: true}
		w := start(t, p)
		w.send(`{"jsonrpc":"2.0","id":"h","method":"hello","params":{"protocol":1,"alcoveVersion":"0.4.0"}}`)
		first := w.next(t, 5*time.Second)
		if first == nil {
			t.Fatal("no frame")
		}
		if _, isReq := first["method"]; isReq || string(first["id"]) != `"h"` {
			t.Fatalf("round %d: first frame is not the hello response: %v", i, first)
		}
		second := w.next(t, 5*time.Second)
		if second == nil || string(second["method"]) != `"ui.register"` {
			t.Fatalf("round %d: the host call from Ready did not follow: %v", i, second)
		}
		w.stop()
	}
}

func TestInvariantProtocolMismatchRejected(t *testing.T) {
	for _, proto := range []string{"0", "2", "-1", "1.5", `"1"`} {
		p := &hsPlugin{}
		w := start(t, p)
		w.send(`{"jsonrpc":"2.0","id":1,"method":"hello","params":{"protocol":` + proto + `}}`)
		r := w.next(t, 2*time.Second)
		var e jsonrpc.Error
		if r == nil || json.Unmarshal(r["error"], &e) != nil || e.Code != jsonrpc.CodeInvalidParams {
			t.Fatalf("protocol %s: %v", proto, r)
		}
		w.send(`{"jsonrpc":"2.0","id":2,"method":"launchHook","params":{"workspaceId":"w"}}`)
		if r := w.next(t, 300*time.Millisecond); r != nil {
			t.Fatalf("protocol %s: request answered without a handshake: %v", proto, r)
		}
		if p.readyCalls.Load() != 0 || p.launches.Load() != 0 {
			t.Fatalf("protocol %s: plugin code ran", proto)
		}
		w.stop()
	}
}

func TestInvariantRequestsBeforeHelloWait(t *testing.T) {
	for i := 0; i < 50; i++ {
		p := &hsPlugin{}
		w := start(t, p)
		w.send(`{"jsonrpc":"2.0","id":"L","method":"launchHook","params":{"workspaceId":"w1"}}`)
		if r := w.next(t, 50*time.Millisecond); r != nil {
			t.Fatalf("answered before hello: %v", r)
		}
		if p.launches.Load() != 0 {
			t.Fatal("LaunchHook ran before hello")
		}
		w.send(`{"jsonrpc":"2.0","id":"h","method":"hello","params":{"protocol":1}}`)
		got := map[string]string{}
		for k := 0; k < 2; k++ {
			r := w.next(t, 5*time.Second)
			got[string(r["id"])] = string(r["result"])
		}
		if !strings.Contains(got[`"L"`], `"WS":"w1"`) || got[`"h"`] == "" {
			t.Fatalf("round %d: %v", i, got)
		}
		w.stop()
	}
}

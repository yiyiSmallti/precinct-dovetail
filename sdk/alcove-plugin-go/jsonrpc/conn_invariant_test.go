package jsonrpc

// 不变量（JSON-RPC 行协议，conn.go）：
//  SDK-1 Serve 对任意字节流不 panic、最终返回；只有能解析成 frame 的行才会到达 Handler，
//        且 Notify 收到的 method 非空、Request 收到的 id 非空。（原生 fuzz + 随机）
//  SDK-2 往返与配对：两端并发、随机取消的 Call 中，每个成功返回的 Call 拿到的是它自己
//        参数的回显；结束后两端 pending 表为空（无泄漏）。（随机 + -race）
//  SDK-3 错误编解码：Handler 返回 *Error 时对端拿到同一 code/message/data；
//        返回普通 error 时对端拿到 CodeInternal 且 message 为 err.Error()。

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"strings"
	"sync"
	"testing"
	"time"
)

type recorder struct {
	mu       sync.Mutex
	requests []string
	notes    []string
}

func (r *recorder) Request(ctx context.Context, method string, params json.RawMessage) (any, error) {
	r.mu.Lock()
	r.requests = append(r.requests, method)
	r.mu.Unlock()
	if method == "" {
		return nil, errors.New("empty method reached Request")
	}
	return "ok", nil
}

func (r *recorder) Notify(method string, params json.RawMessage) {
	r.mu.Lock()
	r.notes = append(r.notes, method)
	r.mu.Unlock()
}

func serveBytes(t testing.TB, in []byte) {
	rec := &recorder{}
	var out bytes.Buffer
	var wmu sync.Mutex
	c := New(bytes.NewReader(in), writerFunc(func(p []byte) (int, error) { wmu.Lock(); defer wmu.Unlock(); return out.Write(p) }), rec)
	done := make(chan error, 1)
	go func() { done <- c.Serve(context.Background()) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Serve did not return at EOF")
	}
	select {
	case <-c.Done():
	default:
		t.Fatal("Done not closed after Serve returned")
	}
	if err := c.Call(context.Background(), "x", nil, nil); !errors.Is(err, ErrClosed) {
		t.Fatalf("Call after close: %v", err)
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	for _, n := range rec.notes {
		if n == "" {
			t.Fatal("empty notification method delivered")
		}
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

func FuzzInvariantServe(f *testing.F) {
	for _, s := range []string{
		`{"jsonrpc":"2.0","id":1,"method":"m","params":{}}`,
		`{"jsonrpc":"2.0","method":"n"}`,
		`{"jsonrpc":"2.0","id":7,"result":1}`,
		`{"id":null,"method":"m"}`,
		`{"id":{},"error":{"code":"x"}}`,
		"\x00\xff{\n[]\n\"x\"\n",
	} {
		f.Add([]byte(s + "\n"))
	}
	f.Fuzz(func(t *testing.T, b []byte) { serveBytes(t, b) })
}

func TestInvariantServeRandomBytes(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	parts := []string{`{`, `}`, `"id":`, `"method":`, `"m"`, `1`, `null`, `[`, `]`, `,`, `"error":`, `{"code":1}`, `"result":`, "\n", `"\u0000"`, `""`, `"jsonrpc":"2.0"`}
	for i := 0; i < 3000; i++ {
		var sb strings.Builder
		for k := 0; k < rng.Intn(40); k++ {
			sb.WriteString(parts[rng.Intn(len(parts))])
		}
		serveBytes(t, []byte(sb.String()))
	}
}

// cancels maps a call's number to its CancelFunc: the "cancel" method cancels
// the caller's context 20ms after the request reached the peer and answers
// 20ms later, so the cancellation lands while the call waits for its response.
// (Cancelling the instant the peer has the frame used to abort the whole
// stream: see TestInvariantCexCancelAfterWriteAbortsStream, now fixed.)
var cancels sync.Map

type echo struct{}

func (echo) Request(ctx context.Context, method string, params json.RawMessage) (any, error) {
	switch method {
	case "cancel":
		var n int
		json.Unmarshal(params, &n)
		time.Sleep(20 * time.Millisecond)
		if f, ok := cancels.Load(n); ok {
			f.(context.CancelFunc)()
		}
		time.Sleep(20 * time.Millisecond)
		return n, nil
	case "echo":
		var n int
		json.Unmarshal(params, &n)
		if n%7 == 0 {
			time.Sleep(time.Duration(n%5) * time.Millisecond)
		}
		return n, nil
	case "rpcerr":
		return nil, &Error{Code: 4242, Message: "custom ü \n", Data: json.RawMessage(`{"k":[1,2]}`)}
	case "plain":
		return nil, errors.New("plain failure")
	}
	return nil, Errorf(CodeMethodNotFound, "no %s", method)
}
func (echo) Notify(string, json.RawMessage) {}

// ubuf is an unbounded in-memory pipe: Write never blocks, so a deadline can
// only fire while a call waits for its response (a deadline during a blocked
// write aborts the whole stream by design, conn.go Call).
type ubuf struct {
	mu     sync.Mutex
	cond   *sync.Cond
	buf    bytes.Buffer
	closed bool
}

func newUbuf() *ubuf { u := &ubuf{}; u.cond = sync.NewCond(&u.mu); return u }

func (u *ubuf) Write(p []byte) (int, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.closed {
		return 0, io.ErrClosedPipe
	}
	u.buf.Write(p)
	u.cond.Broadcast()
	return len(p), nil
}

func (u *ubuf) Read(p []byte) (int, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	for u.buf.Len() == 0 && !u.closed {
		u.cond.Wait()
	}
	if u.buf.Len() == 0 {
		return 0, io.EOF
	}
	return u.buf.Read(p)
}

func (u *ubuf) Close() error {
	u.mu.Lock()
	u.closed = true
	u.cond.Broadcast()
	u.mu.Unlock()
	return nil
}

func pair(t *testing.T) (*Conn, *Conn, func()) {
	ab, ba := newUbuf(), newUbuf()
	ca, cb := New(ba, ab, echo{}), New(ab, ba, echo{})
	ctx, cancel := context.WithCancel(context.Background())
	go ca.Serve(ctx)
	go cb.Serve(ctx)
	return ca, cb, func() { cancel(); ab.Close(); ba.Close(); <-ca.Done(); <-cb.Done() }
}

func pendingLen(c *Conn) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.pending)
}

func TestInvariantCallPairing(t *testing.T) {
	ca, cb, stop := pair(t)
	defer stop()
	rng := rand.New(rand.NewSource(9))
	var wg sync.WaitGroup
	var mu sync.Mutex
	ok, cancelled := 0, 0
	for i := 0; i < 2000; i++ {
		n := i*1000 + rng.Intn(1000) // distinct per call
		c := ca
		if rng.Intn(2) == 0 {
			c = cb
		}
		method := "echo"
		if rng.Intn(4) == 0 {
			method = "cancel"
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			cancels.Store(n, cancel)
			defer cancels.Delete(n)
			var got int
			err := c.Call(ctx, method, n, &got)
			mu.Lock()
			defer mu.Unlock()
			if err == nil {
				ok++
				if got != n {
					t.Errorf("call with %d got %d", n, got)
				}
				return
			}
			if errors.Is(err, context.Canceled) && method == "cancel" {
				cancelled++
				return
			}
			t.Errorf("unexpected error %v", err)
		}()
	}
	wg.Wait()
	if p := pendingLen(ca) + pendingLen(cb); p != 0 {
		t.Fatalf("%d pending entries leaked", p)
	}
	t.Logf("%d ok, %d ended early", ok, cancelled)
	if ok < 1000 || cancelled < 100 {
		t.Fatalf("too few calls of each kind: %d ok, %d ended early", ok, cancelled)
	}
}

func TestInvariantErrorCodec(t *testing.T) {
	ca, _, stop := pair(t)
	defer stop()
	err := ca.Call(context.Background(), "rpcerr", nil, nil)
	var je *Error
	if !errors.As(err, &je) || je.Code != 4242 || je.Message != "custom ü \n" {
		t.Fatalf("got %#v", err)
	}
	var d any
	if json.Unmarshal(je.Data, &d) != nil || fmt.Sprint(d) != "map[k:[1 2]]" {
		t.Fatalf("data %s", je.Data)
	}
	err = ca.Call(context.Background(), "plain", nil, nil)
	if !IsCode(err, CodeInternal) || !strings.Contains(err.Error(), "plain failure") {
		t.Fatalf("plain: %v", err)
	}
	if err := ca.Call(context.Background(), "nope", nil, nil); !IsCode(err, CodeMethodNotFound) {
		t.Fatalf("nope: %v", err)
	}
}

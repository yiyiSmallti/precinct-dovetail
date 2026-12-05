// Package jsonrpc is a bidirectional JSON-RPC 2.0 endpoint over a byte
// stream, one frame per line: the framing of Alcove host extension protocol
// v1 (sidecar stdio) and of the daily-tools host interface v1 (local IPC).
// A frame with id and method is a request, id alone a response, method alone
// a notification. Lines that are not JSON are ignored; a response whose
// members do not decode (an error that is not an error object) still ends
// its call, with an error.
package jsonrpc

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"sync"
	"time"
)

// Standard and shared error codes.
const (
	CodeInvalidParams  = -32602
	CodeMethodNotFound = -32601
	CodeInternal       = -32603
)

// Error is a JSON-RPC error object; handlers return it to choose the code.
type Error struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

func (e *Error) Error() string { return fmt.Sprintf("jsonrpc %d: %s", e.Code, e.Message) }

// Errorf builds an *Error.
func Errorf(code int, format string, a ...any) *Error {
	return &Error{Code: code, Message: fmt.Sprintf(format, a...)}
}

// IsCode reports whether err is a JSON-RPC error with code.
func IsCode(err error, code int) bool {
	var e *Error
	return errors.As(err, &e) && e.Code == code
}

// ErrClosed is returned for calls on a closed connection, and for calls that
// were pending when it closed.
var ErrClosed = errors.New("jsonrpc: connection closed")

// Handler serves the peer's requests and notifications. Requests run on their
// own goroutine; notifications run in order on the reading goroutine, so they
// must not block.
type Handler interface {
	Request(ctx context.Context, method string, params json.RawMessage) (any, error)
	Notify(method string, params json.RawMessage)
}

// HandlerFuncs adapts two functions to Handler; either may be nil.
type HandlerFuncs struct {
	OnRequest func(ctx context.Context, method string, params json.RawMessage) (any, error)
	OnNotify  func(method string, params json.RawMessage)
}

func (h HandlerFuncs) Request(ctx context.Context, method string, params json.RawMessage) (any, error) {
	if h.OnRequest == nil {
		return nil, Errorf(CodeMethodNotFound, "method not found: %s", method)
	}
	return h.OnRequest(ctx, method, params)
}

func (h HandlerFuncs) Notify(method string, params json.RawMessage) {
	if h.OnNotify != nil {
		h.OnNotify(method, params)
	}
}

type frame struct {
	JSONRPC string           `json:"jsonrpc"`
	ID      *json.RawMessage `json:"id,omitempty"`
	Method  string           `json:"method,omitempty"`
	Params  json.RawMessage  `json:"params,omitempty"`
	Result  json.RawMessage  `json:"result,omitempty"`
	Error   *Error           `json:"error,omitempty"`
}

// Conn is one endpoint. Start reading with Serve.
type Conn struct {
	r       io.Reader
	w       io.Writer
	handler Handler

	wmu     sync.Mutex
	mu      sync.Mutex
	next    int64
	pending map[string]chan frame
	closed  bool
	done    chan struct{}
}

// New wraps a stream. h may be nil (every request gets method-not-found).
func New(r io.Reader, w io.Writer, h Handler) *Conn {
	if h == nil {
		h = HandlerFuncs{}
	}
	return &Conn{r: r, w: w, handler: h, pending: map[string]chan frame{}, done: make(chan struct{})}
}

// Serve reads frames until the stream ends, then fails pending calls. ctx is
// passed to request handlers. It returns nil on EOF.
func (c *Conn) Serve(ctx context.Context) error {
	sc := bufio.NewScanner(c.r)
	sc.Buffer(make([]byte, 64*1024), 64<<20)
	for sc.Scan() {
		var f frame
		if json.Unmarshal(sc.Bytes(), &f) != nil {
			var ok bool
			if f, ok = salvageResponse(sc.Bytes()); !ok {
				continue
			}
		}
		switch {
		case f.ID != nil && f.Method != "":
			go c.answer(ctx, f)
		case f.ID != nil:
			key := string(*f.ID)
			c.mu.Lock()
			ch := c.pending[key]
			delete(c.pending, key)
			c.mu.Unlock()
			if ch != nil {
				ch <- f
			}
		case f.Method != "":
			c.handler.Notify(f.Method, f.Params)
		}
	}
	c.shut()
	return sc.Err()
}

// salvageResponse reads a response frame the strict decoding refused (an
// error that is not an error object, a jsonrpc member that is not a
// string…): the call it answers ends with an error instead of waiting for an
// answer that already came. Anything that is not a response stays ignored.
func salvageResponse(line []byte) (frame, bool) {
	var l struct {
		ID     *json.RawMessage `json:"id"`
		Method json.RawMessage  `json:"method"`
		Result json.RawMessage  `json:"result"`
		Error  json.RawMessage  `json:"error"`
	}
	if json.Unmarshal(line, &l) != nil || l.ID == nil || string(*l.ID) == "null" || len(l.Method) > 0 {
		return frame{}, false
	}
	f := frame{ID: l.ID, Result: l.Result}
	if len(l.Error) > 0 && string(l.Error) != "null" {
		var e Error
		if json.Unmarshal(l.Error, &e) != nil {
			var msg string
			if json.Unmarshal(l.Error, &msg) != nil {
				msg = string(l.Error)
			}
			e = Error{Code: CodeInternal, Message: "malformed error in response: " + msg}
		}
		f.Error = &e
	}
	return f, true
}

// Done is closed once the connection stopped reading.
func (c *Conn) Done() <-chan struct{} { return c.done }

func (c *Conn) shut() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return
	}
	c.closed = true
	for k, ch := range c.pending {
		close(ch)
		delete(c.pending, k)
	}
	close(c.done)
}

// abort closes the stream, when it can be closed, after a write was cut short:
// a partly written frame leaves it unusable.
func (c *Conn) abort() {
	for _, x := range []any{c.w, c.r} {
		if cl, ok := x.(io.Closer); ok {
			cl.Close()
		}
	}
}

// Then wraps a request result with a function run after the response frame
// was written, e.g. to start talking only once a handshake answer is out.
type Then struct {
	Result any
	After  func()
}

func (c *Conn) answer(ctx context.Context, f frame) {
	out := frame{ID: f.ID}
	res, err := c.handler.Request(ctx, f.Method, f.Params)
	var after func()
	if t, ok := res.(Then); ok {
		res, after = t.Result, t.After
	}
	if after != nil {
		defer after()
	}
	if err == nil {
		var b []byte
		if b, err = json.Marshal(res); err == nil {
			out.Result = b
		}
	}
	if err != nil {
		var je *Error
		if !errors.As(err, &je) {
			je = &Error{Code: CodeInternal, Message: err.Error()}
		}
		out.Error = je
	}
	c.send(out)
}

// encode renders f as json.Marshal does, with a newline. Params and Result
// always come from json.Marshal here, so they are compact and HTML-escaped
// already and are copied as they are: compacting them again would scan each
// payload twice more per call. The id and the error still go through
// json.Marshal, since they may come from the peer or a handler.
func encode(f frame) ([]byte, error) {
	b := make([]byte, 0, len(f.Params)+len(f.Result)+64)
	b = append(b, `{"jsonrpc":"2.0"`...)
	if f.ID != nil {
		id, err := json.Marshal(*f.ID)
		if err != nil {
			return nil, err
		}
		b = append(append(b, `,"id":`...), id...)
	}
	if f.Method != "" {
		m, err := json.Marshal(f.Method)
		if err != nil {
			return nil, err
		}
		b = append(append(b, `,"method":`...), m...)
	}
	if len(f.Params) > 0 {
		b = append(append(b, `,"params":`...), f.Params...)
	}
	if len(f.Result) > 0 {
		b = append(append(b, `,"result":`...), f.Result...)
	}
	if f.Error != nil {
		e, err := json.Marshal(f.Error)
		if err != nil {
			return nil, err
		}
		b = append(append(b, `,"error":`...), e...)
	}
	return append(b, '}', '\n'), nil
}

func (c *Conn) send(f frame) error {
	b, err := encode(f)
	if err != nil {
		return err
	}
	c.wmu.Lock()
	defer c.wmu.Unlock()
	_, err = c.w.Write(b)
	return err
}

// abortGrace is how long a write that outlived its call's deadline may still
// take before the stream is taken for stuck and closed.
const abortGrace = 250 * time.Millisecond

// Call sends a request and decodes its result into out (nil to discard).
func (c *Conn) Call(ctx context.Context, method string, params, out any) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return ErrClosed
	}
	c.next++
	key := strconv.FormatInt(c.next, 10)
	ch := make(chan frame, 1)
	c.pending[key] = ch
	c.mu.Unlock()
	drop := func() {
		c.mu.Lock()
		delete(c.pending, key)
		c.mu.Unlock()
	}

	id := json.RawMessage(key)
	f := frame{ID: &id, Method: method}
	if params != nil {
		b, err := json.Marshal(params)
		if err != nil {
			drop()
			return err
		}
		f.Params = b
	}
	// A peer that stops reading can block the write; the deadline still ends
	// the call, and the stream is closed so the stuck writer returns too.
	// The write may also be just finishing as the deadline comes (the peer
	// may already have the frame): then nothing is stuck and the stream,
	// which the connection's other calls share, stays open. So it is only
	// closed when the write is still not done abortGrace later.
	sent := make(chan error, 1)
	go func() { sent <- c.send(f) }()
	select {
	case err := <-sent:
		if err != nil {
			drop()
			return err
		}
	case <-ctx.Done():
		drop()
		go func() {
			t := time.NewTimer(abortGrace)
			defer t.Stop()
			select {
			case <-sent:
			case <-t.C:
				c.abort()
			}
		}()
		return ctx.Err()
	}
	select {
	case r, ok := <-ch:
		if !ok {
			return ErrClosed
		}
		if r.Error != nil {
			return r.Error
		}
		if out != nil && len(r.Result) > 0 {
			return json.Unmarshal(r.Result, out)
		}
		return nil
	case <-ctx.Done():
		drop()
		return ctx.Err()
	}
}

// Notify sends a notification.
func (c *Conn) Notify(method string, params any) error {
	f := frame{Method: method}
	if params != nil {
		b, err := json.Marshal(params)
		if err != nil {
			return err
		}
		f.Params = b
	}
	return c.send(f)
}

// Package im connects the daily sidecar to official direct-message transports.
package im

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	QQ     = "qq"
	WeChat = "wechat"
)

var ErrSessionExpired = errors.New("IM account session expired")
var errChannel = errors.New("unsupported IM channel")
var errResponse = errors.New("invalid IM service response")

type Credentials struct{ AppID, Secret, BotToken, BotID, BaseURL string }
type Message struct {
	ID, Sender, Chat, Text, ContextToken string
	At                                   time.Time
}

type transport struct {
	http *http.Client
	open func(context.Context, string) error
	qq   qqTokens
}

func newTransport(rt http.RoundTripper, open func(context.Context, string) error) *transport {
	return &transport{
		http: &http.Client{Transport: rt, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		open: open,
		qq:   qqTokens{lock: make(chan struct{}, 1)},
	}
}

var production = newTransport(nil, openBrowser)

func Pair(ctx context.Context, channel string, save func(Credentials) error) error {
	return production.pair(ctx, channel, save)
}

// Listen commits batches synchronously. Callers should upsert IDs and store the
// opaque account-specific cursor in the same transaction. A transient failure
// returns control to the host, which may retry with its last durable cursor.
func Listen(ctx context.Context, channel string, c Credentials, cursor string, commit func([]Message, string) error, ready func()) error {
	return production.listen(ctx, channel, c, cursor, commit, ready)
}

type commitBatch func([]Message, string) error

func (t *transport) listen(ctx context.Context, channel string, c Credentials, cursor string, commit commitBatch, ready func()) error {
	if err := validate(channel, c); err != nil {
		return err
	}
	if commit == nil {
		return errors.New("missing IM storage callback")
	}
	if ready == nil {
		ready = func() {}
	}
	if channel == QQ {
		return t.listenQQ(ctx, c, cursor, commit, ready)
	}
	return t.listenWeChat(ctx, c, cursor, commit, ready)
}

func Reply(ctx context.Context, channel string, c Credentials, m Message, idempotencyKey, text string) error {
	return production.reply(ctx, channel, c, m, idempotencyKey, text)
}
func (t *transport) reply(ctx context.Context, channel string, c Credentials, m Message, key, text string) error {
	if err := validate(channel, c); err != nil {
		return err
	}
	if key == "" || strings.TrimSpace(text) == "" || m.Chat == "" {
		return errors.New("incomplete IM reply")
	}
	if channel == QQ {
		return t.replyQQ(ctx, c, m, key, text)
	}
	return t.replyWeChat(ctx, c, m, key, text)
}

func (t *transport) request(ctx context.Context, method, endpoint string, headers http.Header, body, result any) error {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return errors.New("invalid IM request")
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, rd)
	if err != nil {
		return errors.New("invalid IM request")
	}
	req.Header = headers.Clone()
	if req.Header == nil {
		req.Header = make(http.Header)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := t.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New("IM service unavailable")
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized {
		return ErrSessionExpired
	}
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("IM service HTTP %d", resp.StatusCode)
	}
	const limit = 8 << 20
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil || len(data) > limit {
		return errResponse
	}
	data = bytes.TrimSpace(data)
	if len(data) == 0 || data[0] != '{' || json.Unmarshal(data, result) != nil {
		return errResponse
	}
	return nil
}

// Service-issued redirects are data, too. Never send a token or PIN to a
// caller-selected origin, including during automatic HTTP redirects.
func officialURL(raw, scheme, domain string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != scheme || u.User != nil || u.Port() != "" || u.Host != u.Hostname() || u.Fragment != "" {
		return nil, errors.New("invalid IM service address")
	}
	host := u.Hostname()
	if host != domain && !strings.HasSuffix(host, "."+domain) {
		return nil, errors.New("unrecognized IM service address")
	}
	return u, nil
}

func persist(commit commitBatch, items []Message, cursor string) error {
	if err := commit(items, cursor); err != nil {
		return errors.New("could not persist IM batch")
	}
	return nil
}

func pause(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

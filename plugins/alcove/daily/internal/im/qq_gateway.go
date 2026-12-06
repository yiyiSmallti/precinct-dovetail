package im

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/coder/websocket"
)

type qqCursor struct {
	Session string `json:"session_id"`
	Seq     uint32 `json:"seq"`
}
type qqEvent struct {
	Op   *int            `json:"op"`
	Seq  *uint32         `json:"s"`
	Type string          `json:"t"`
	Data json.RawMessage `json:"d"`
}

var errResume = errors.New("QQ gateway session cannot resume")
var errReconnect = errors.New("QQ gateway requested reconnect")

func (t *transport) listenQQ(ctx context.Context, c Credentials, raw string, commit commitBatch, ready func()) error {
	var cur qqCursor
	if raw != "" && (json.Unmarshal([]byte(raw), &cur) != nil || cur.Session == "") {
		return errors.New("invalid QQ cursor")
	}
	authRetried := false
	notify := func() {
		authRetried = false
		if ready != nil {
			ready()
			ready = nil
		}
	}
	for {
		var gateway struct {
			URL string `json:"url"`
		}
		token, err := t.qqRequest(ctx, c, "GET", "/gateway/bot", nil, &gateway)
		if err != nil {
			return err
		}
		if _, err := officialURL(gateway.URL, "wss", "bot.qq.com"); err != nil {
			if _, err = officialURL(gateway.URL, "wss", "sgroup.qq.com"); err != nil {
				return err
			}
		}
		resuming := cur.Session != ""
		err = t.qqSocket(ctx, gateway.URL, token, &cur, commit, notify)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if errors.Is(err, ErrSessionExpired) && !authRetried {
			if _, err := t.qqToken(ctx, c, token); err != nil {
				return err
			}
			authRetried = true
		} else if resuming && errors.Is(err, errResume) {
			// The old cursor remains durable until a new READY is committed.
			cur = qqCursor{}
		} else if !errors.Is(err, errReconnect) {
			return err
		}
		if err := pause(ctx, time.Second); err != nil {
			return err
		}
	}
}

func receiveQQ(ctx context.Context, ws *websocket.Conn) (qqEvent, error) {
	_, data, err := ws.Read(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return qqEvent{}, ctx.Err()
		}
		code := websocket.CloseStatus(err)
		switch code {
		case 4006, 4007, 4009:
			return qqEvent{}, errResume
		case 4004:
			return qqEvent{}, ErrSessionExpired
		}
		return qqEvent{}, fmt.Errorf("QQ gateway disconnected (status %d)", code)
	}
	var event qqEvent
	if json.Unmarshal(data, &event) != nil || event.Op == nil {
		return qqEvent{}, errResponse
	}
	return event, nil
}
func sendQQ(ctx context.Context, ws *websocket.Conn, op int, data any) error {
	frame, err := json.Marshal(map[string]any{"op": op, "d": data})
	if err != nil {
		return errors.New("invalid QQ gateway request")
	}
	writeCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := ws.Write(writeCtx, websocket.MessageText, frame); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New("QQ gateway write failed")
	}
	return nil
}

func (t *transport) qqSocket(ctx context.Context, endpoint, token string, cur *qqCursor, commit commitBatch, ready func()) error {
	connectCtx, stopConnect := context.WithTimeout(ctx, 15*time.Second)
	defer stopConnect()
	ws, _, err := websocket.Dial(connectCtx, endpoint, &websocket.DialOptions{HTTPClient: t.http})
	if err != nil {
		return errors.New("could not connect to QQ gateway")
	}
	defer ws.CloseNow()
	ws.SetReadLimit(1 << 20)
	first, err := receiveQQ(connectCtx, ws)
	if err != nil {
		return err
	}
	var hello struct {
		Interval int `json:"heartbeat_interval"`
	}
	if *first.Op != 10 || json.Unmarshal(first.Data, &hello) != nil || hello.Interval <= 0 || hello.Interval > 300000 {
		return errResponse
	}
	if cur.Session != "" {
		err = sendQQ(connectCtx, ws, 6, map[string]any{"token": token, "session_id": cur.Session, "seq": cur.Seq})
	} else {
		err = sendQQ(connectCtx, ws, 2, map[string]any{"token": "QQBot " + token, "intents": 1 << 25, "shard": [2]int{0, 1}})
	}
	if err != nil {
		return err
	}
	stopConnect()

	// Read concurrently so a quiet connection still sends heartbeats. Join the
	// reader on every exit, including failures from the persistence callback.
	readCtx, stopRead := context.WithCancel(ctx)
	type packet struct {
		event qqEvent
		err   error
	}
	packets := make(chan packet)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			event, err := receiveQQ(readCtx, ws)
			select {
			case packets <- packet{event, err}:
			case <-readCtx.Done():
				return
			}
			if err != nil {
				return
			}
		}
	}()
	defer func() { stopRead(); ws.CloseNow(); <-done }()
	ticker := time.NewTicker(time.Duration(hello.Interval) * time.Millisecond)
	defer ticker.Stop()
	login := time.NewTimer(30 * time.Second)
	defer login.Stop()
	awaitingAck := false
	heartbeat := func() error {
		var seq any
		if cur.Session != "" {
			seq = cur.Seq
		}
		return sendQQ(ctx, ws, 1, seq)
	}
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-login.C:
			return errors.New("QQ gateway login timed out")
		case <-ticker.C:
			if awaitingAck {
				return errors.New("QQ gateway heartbeat timed out")
			}
			if err := heartbeat(); err != nil {
				return err
			}
			awaitingAck = true
		case p := <-packets:
			if p.err != nil {
				return p.err
			}
			event := p.event
			switch *event.Op {
			case 0:
				if err := dispatchQQ(event, cur, commit); err != nil {
					return err
				}
				if event.Type == "READY" || event.Type == "RESUMED" {
					login.Stop()
					ready()
				}
			case 1:
				if err := heartbeat(); err != nil {
					return err
				}
			case 7:
				return errReconnect
			case 9:
				return errResume
			case 11:
				awaitingAck = false
			}
		}
	}
}
func dispatchQQ(event qqEvent, cur *qqCursor, commit commitBatch) error {
	if event.Seq == nil {
		return errResponse
	}
	next := *cur
	if event.Type == "READY" {
		var login struct {
			Session string `json:"session_id"`
		}
		if json.Unmarshal(event.Data, &login) != nil || login.Session == "" {
			return errResponse
		}
		next.Session = login.Session
	} else if cur.Session == "" {
		return errResponse
	}
	next.Seq = *event.Seq
	if next.Session == cur.Session && next.Seq <= cur.Seq {
		return nil
	}
	var batch []Message
	if event.Type == "C2C_MESSAGE_CREATE" {
		var msg struct {
			ID        string    `json:"id"`
			Content   string    `json:"content"`
			Timestamp time.Time `json:"timestamp"`
			Author    struct {
				OpenID string `json:"user_openid"`
				ID     string `json:"id"`
				Bot    bool   `json:"bot"`
			} `json:"author"`
		}
		if json.Unmarshal(event.Data, &msg) != nil {
			return errResponse
		}
		if !msg.Author.Bot && msg.Content != "" {
			sender := msg.Author.OpenID
			if sender == "" {
				sender = msg.Author.ID
			}
			if msg.ID == "" || sender == "" {
				return errResponse
			}
			batch = []Message{{ID: msg.ID, Sender: sender, Chat: sender, Text: msg.Content, At: msg.Timestamp}}
		}
	}
	raw, err := json.Marshal(next)
	if err != nil {
		return errResponse
	}
	if err := persist(commit, batch, string(raw)); err != nil {
		return err
	}
	*cur = next
	return nil
}

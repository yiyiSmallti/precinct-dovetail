package im

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const weChatOrigin = "https://ilinkai.weixin.qq.com"
const weChatVersion = "3.0.0/precinct-dovetail"

func weChatBase(raw string) (string, error) {
	if raw == "" {
		return weChatOrigin, nil
	}
	u, err := officialURL(raw, "https", "weixin.qq.com")
	if err != nil {
		return "", err
	}
	if (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.ForceQuery {
		return "", errors.New("invalid WeChat API origin")
	}
	return "https://" + u.Host, nil
}

type weChatResult struct {
	Ret     int `json:"ret"`
	ErrCode int `json:"errcode"`
}

func (r weChatResult) check() error {
	if r.Ret == -14 || r.ErrCode == -14 {
		return ErrSessionExpired
	}
	if r.Ret != 0 || r.ErrCode != 0 {
		return fmt.Errorf("WeChat service error (%d, %d)", r.Ret, r.ErrCode)
	}
	return nil
}

func (t *transport) wxRequest(ctx context.Context, base, path, token string, body map[string]any, result any, timeout time.Duration) error {
	base, err := weChatBase(base)
	if err != nil {
		return err
	}
	headers := make(http.Header)
	headers.Set("iLink-App-Id", "bot")
	headers.Set("iLink-App-ClientVersion", strconv.Itoa(3<<16))
	method := http.MethodGet
	if body != nil {
		method = http.MethodPost
		var random [4]byte
		rand.Read(random[:])
		uin := strconv.FormatUint(uint64(binary.BigEndian.Uint32(random[:])), 10)
		headers.Set("X-WECHAT-UIN", base64.StdEncoding.EncodeToString([]byte(uin)))
		headers.Set("AuthorizationType", "ilink_bot_token")
	}
	if token != "" {
		headers.Set("Authorization", "Bearer "+token)
		body["base_info"] = map[string]string{"channel_version": weChatVersion, "bot_agent": "Precinct-Dovetail/1"}
	}
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return t.request(reqCtx, method, base+"/ilink/bot/"+path, headers, body, result)
}

type wxItem struct {
	Type int `json:"type"`
	Text struct {
		Text string `json:"text"`
	} `json:"text_item"`
}
type wxMessage struct {
	ID       json.Number `json:"message_id"`
	ClientID string      `json:"client_id"`
	From     string      `json:"from_user_id"`
	Group    string      `json:"group_id"`
	Type     int         `json:"message_type"`
	Context  string      `json:"context_token"`
	TimeMS   int64       `json:"create_time_ms"`
	Items    []wxItem    `json:"item_list"`
}

func (t *transport) listenWeChat(ctx context.Context, c Credentials, cursor string, commit commitBatch, ready func()) error {
	timeout := 35 * time.Second
	for {
		var update struct {
			weChatResult
			Messages  []wxMessage `json:"msgs"`
			Cursor    string      `json:"get_updates_buf"`
			TimeoutMS int64       `json:"longpolling_timeout_ms"`
		}
		err := t.wxRequest(ctx, c.BaseURL, "getupdates", c.BotToken, map[string]any{"get_updates_buf": cursor}, &update, timeout+5*time.Second)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return errors.New("WeChat update poll timed out")
		}
		if err != nil {
			return err
		}
		if err := update.check(); err != nil {
			return err
		}
		var batch []Message
		for _, msg := range update.Messages {
			if msg.Type != 1 || msg.Group != "" {
				continue
			}
			var texts []string
			for _, item := range msg.Items {
				if item.Type == 1 && item.Text.Text != "" {
					texts = append(texts, item.Text.Text)
				}
			}
			if len(texts) == 0 {
				continue
			}
			id := msg.ID.String()
			if id == "" {
				id = msg.ClientID
			}
			if id == "" || msg.From == "" {
				return errResponse
			}
			m := Message{ID: id, Sender: msg.From, Chat: msg.From, ContextToken: msg.Context, Text: strings.Join(texts, "\n")}
			if msg.TimeMS != 0 {
				m.At = time.UnixMilli(msg.TimeMS).UTC()
			}
			batch = append(batch, m)
		}
		next := update.Cursor
		if next == "" {
			next = cursor
		}
		if len(batch) > 0 || next != cursor {
			if err := persist(commit, batch, next); err != nil {
				return err
			}
			cursor = next
		}
		if ready != nil {
			ready()
			ready = nil
		}
		if update.TimeoutMS >= 1000 && update.TimeoutMS <= 120000 {
			timeout = time.Duration(update.TimeoutMS) * time.Millisecond
		}
	}
}

func (t *transport) replyWeChat(ctx context.Context, c Credentials, m Message, key, text string) error {
	if m.ContextToken == "" {
		return errors.New("missing WeChat reply context")
	}
	msg := map[string]any{
		"from_user_id": "", "to_user_id": m.Chat, "context_token": m.ContextToken, "client_id": key,
		"message_type": 2, "message_state": 2, "item_list": []any{map[string]any{"type": 1, "text_item": map[string]string{"text": text}}},
	}
	var response weChatResult
	if err := t.wxRequest(ctx, c.BaseURL, "sendmessage", c.BotToken, map[string]any{"msg": msg}, &response, 15*time.Second); err != nil {
		return err
	}
	return response.check()
}

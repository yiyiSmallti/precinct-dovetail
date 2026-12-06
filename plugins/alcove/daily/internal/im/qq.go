package im

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const qqAPI = "https://api.bot.qq.com"

type qqTokens struct {
	lock                 chan struct{}
	appID, secret, token string
	until                time.Time
}

// An access token is shared by the listener and replies. Waiting for another
// exchange remains cancellable. A rejected token can be refreshed once.
func (t *transport) qqToken(ctx context.Context, c Credentials, rejected string) (string, error) {
	select {
	case t.qq.lock <- struct{}{}:
	case <-ctx.Done():
		return "", ctx.Err()
	}
	defer func() { <-t.qq.lock }()
	q := &t.qq
	if q.appID == c.AppID && q.secret == c.Secret && q.token != rejected && time.Now().Before(q.until) {
		return q.token, nil
	}
	var r struct {
		Token   string      `json:"access_token"`
		Expires json.Number `json:"expires_in"`
		Code    int         `json:"code"`
	}
	reqCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	err := t.request(reqCtx, "POST", qqAPI+"/app/getAppAccessToken", nil, map[string]string{"appId": c.AppID, "clientSecret": c.Secret}, &r)
	if err != nil {
		return "", err
	}
	switch r.Code {
	case 100007, 100016, 10004:
		return "", ErrSessionExpired
	}
	if r.Code != 0 {
		return "", fmt.Errorf("QQ token exchange rejected (code %d)", r.Code)
	}
	if r.Token == "" {
		return "", errResponse
	}
	seconds, _ := r.Expires.Int64()
	if seconds > 30 && seconds <= 86400 {
		q.appID, q.secret, q.token = c.AppID, c.Secret, r.Token
		q.until = time.Now().Add(time.Duration(seconds-30) * time.Second)
	}
	return r.Token, nil
}

func (t *transport) qqRequest(ctx context.Context, c Credentials, method, path string, body, out any) (string, error) {
	var rejected string
	for attempt := 0; attempt < 2; attempt++ {
		token, err := t.qqToken(ctx, c, rejected)
		if err != nil {
			return "", err
		}
		headers := make(http.Header)
		headers.Set("Authorization", "QQBot "+token)
		headers.Set("X-Union-Appid", c.AppID)
		reqCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		err = t.request(reqCtx, method, qqAPI+path, headers, body, out)
		cancel()
		if !errors.Is(err, ErrSessionExpired) {
			return token, err
		}
		rejected = token
	}
	return "", ErrSessionExpired
}
func (t *transport) replyQQ(ctx context.Context, c Credentials, m Message, key, text string) error {
	if m.ID == "" || m.Chat == "." || m.Chat == ".." || strings.ContainsAny(m.Chat, "/\\") {
		return errors.New("invalid QQ reply target")
	}
	// QQ deduplicates the pair (msg_id, msg_seq). Keep the sequence stable
	// across sidecar restarts, within the positive signed 32-bit range.
	hash := sha256.Sum256([]byte(key))
	seq := 1 + binary.BigEndian.Uint32(hash[:4])%2147483647
	body := map[string]any{"content": text, "msg_type": 0, "msg_id": m.ID, "msg_seq": seq}
	var response struct {
		ErrCode int    `json:"err_code"`
		Code    int    `json:"code"`
		ID      string `json:"id"`
	}
	_, err := t.qqRequest(ctx, c, "POST", "/v2/users/"+url.PathEscape(m.Chat)+"/messages", body, &response)
	if err != nil {
		return err
	}
	if response.ErrCode != 0 {
		return fmt.Errorf("QQ send failed (code %d)", response.ErrCode)
	}
	if response.Code != 0 {
		return fmt.Errorf("QQ send failed (code %d)", response.Code)
	}
	if response.ID == "" {
		return errResponse
	}
	return nil
}

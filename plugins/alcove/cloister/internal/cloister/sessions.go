package cloister

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// The session repository (Cloister API 1.10.0, Charter ADR 0013), served by
// the sync service.

// SessionsAPI is the first API version with the session repository.
const SessionsAPI = "1.10.0"

// Health is GET /v1/health.
type Health struct {
	Status  string `json:"status"`
	Version string `json:"version"`
}

// Health asks the sync service for its API version.
func (c *Client) Health(ctx context.Context) (Health, error) {
	var h Health
	_, err := c.do(ctx, "GET", join(c.syncURL(), "/v1/health"), "", nil, nil, &h)
	return h, err
}

// VersionAtLeast compares dotted versions ("1.10.0" >= "1.9.2").
func VersionAtLeast(have, want string) bool {
	h, w := strings.Split(strings.TrimPrefix(have, "v"), "."), strings.Split(want, ".")
	for i := 0; i < len(w); i++ {
		var a, b int
		if i < len(h) {
			a, _ = strconv.Atoi(strings.SplitN(h[i], "-", 2)[0])
		}
		b, _ = strconv.Atoi(w[i])
		if a != b {
			return a > b
		}
	}
	return true
}

// SessionsConfig is GET /v1/sessions/config: the organization's session
// masking key.
type SessionsConfig struct {
	RedactionKey string `json:"redaction_key"`
	KeyID        string `json:"key_id"`
}

// SessionsConfig fetches the organization's session masking key.
func (c *Client) SessionsConfig(ctx context.Context, token string) (SessionsConfig, error) {
	var out SessionsConfig
	_, err := c.do(ctx, "GET", join(c.syncURL(), "/v1/sessions/config"), token, nil, nil, &out)
	return out, err
}

// PutSession creates or completes a session's manifest.
func (c *Client) PutSession(ctx context.Context, token, id string, manifest map[string]any) error {
	_, err := c.do(ctx, "PUT", join(c.syncURL(), "/v1/sessions/"+url.PathEscape(id)), token, nil, manifest, nil)
	return err
}

// EndSession closes a session.
func (c *Client) EndSession(ctx context.Context, token, id string, body map[string]any) error {
	_, err := c.do(ctx, "PUT", join(c.syncURL(), "/v1/sessions/"+url.PathEscape(id)+"/end"), token, nil, body, nil)
	return err
}

// SessionSegment is one stored segment as the 409 answer and a successful
// append describe it.
type SessionSegment struct {
	SegmentID string `json:"segment_id"`
	Offset    int    `json:"offset"`
	FirstSeq  int    `json:"first_seq"`
	LastSeq   int    `json:"last_seq"`
}

// SessionConflict is the current part of a 409 offset_conflict: the
// session's length (events) and the segments at or after the offset asked.
type SessionConflict struct {
	Length   int              `json:"length"`
	Segments []SessionSegment `json:"segments"`
}

// AppendResult is a successful append.
type AppendResult struct {
	Length    int  `json:"length"`
	Duplicate bool `json:"duplicate"`
}

// AppendSession sends one JSONL segment at offset. A 409 comes back as an
// *Error whose Current decodes into SessionConflict.
func (c *Client) AppendSession(ctx context.Context, token, id string, offset int, segmentID string, body []byte) (AppendResult, error) {
	u := join(c.syncURL(), "/v1/sessions/"+url.PathEscape(id)+"/events") + "?offset=" + strconv.Itoa(offset) + "&segment_id=" + url.QueryEscape(segmentID)
	req, err := http.NewRequestWithContext(ctx, "POST", u, bytes.NewReader(body))
	if err != nil {
		return AppendResult{}, err
	}
	req.Header.Set("Content-Type", "application/x-ndjson")
	req.Header.Set("Authorization", "Bearer "+token)
	res, err := c.http().Do(req)
	if err != nil {
		return AppendResult{}, err
	}
	defer res.Body.Close()
	b, err := io.ReadAll(io.LimitReader(res.Body, 8<<20))
	if err != nil {
		return AppendResult{}, err
	}
	if res.StatusCode >= 300 {
		return AppendResult{}, decodeError(res.StatusCode, b)
	}
	var out AppendResult
	if err := json.Unmarshal(b, &out); err != nil {
		return out, fmt.Errorf("append session %s: %w", id, err)
	}
	return out, nil
}

// Conflict decodes a 409's current part.
func Conflict(err error) (SessionConflict, bool) {
	e, ok := err.(*Error)
	if !ok || e.Status != http.StatusConflict || len(e.Current) == 0 {
		return SessionConflict{}, false
	}
	var c SessionConflict
	if json.Unmarshal(e.Current, &c) != nil {
		return SessionConflict{}, false
	}
	return c, true
}

// Package cloister is the cloister sidecar's client for the Cloister API v1
// (precinct-cloister contracts/v1/api.md): joining an organization, the
// org_token refresh, the policy snapshot, the device event stream and the
// daily bot endpoints. Field names follow the API's JSON (snake_case);
// Trigger and OutboxMessage are passed through as raw JSON.
package cloister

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

// Client calls one Cloister deployment. AccessURL serves /v1/access/*;
// BotURL serves /v1/bot/* (the same base in a normal deployment).
type Client struct {
	AccessURL  string
	BotURL     string
	SyncURL    string       // /v1/sync/* and /v1/leases/*; "" = AccessURL
	ProjectURL string       // /v1/projects/*; "" = AccessURL
	HTTP       *http.Client // nil: a client with a 30 s timeout (not used for the stream)
	StreamHTTP *http.Client // nil: no timeout
}

// Error is a non-2xx answer: api#/$defs/error plus the status.
type Error struct {
	Status  int             `json:"-"`
	Code    string          `json:"error"`
	Message string          `json:"message"`
	Wipe    bool            `json:"wipe"`
	Current json.RawMessage `json:"current"`
	// DeviceState is the device's state when a call is refused because of
	// it (revoked or rejected); servers before it was added leave it out.
	DeviceState string `json:"device_state,omitempty"`
	// Reason, CanBind and CanCreate come with forge_binding_required (API
	// 1.16.0): why the member has to act, and whether they may bind the
	// Gitea account they have and have Cloister make a new one.
	Reason    string `json:"reason,omitempty"`
	CanBind   bool   `json:"can_bind,omitempty"`
	CanCreate bool   `json:"can_create,omitempty"`
}

func (e *Error) Error() string {
	return fmt.Sprintf("cloister %d %s: %s", e.Status, e.Code, e.Message)
}

// Code returns the API error code of err, or "".
func Code(err error) string {
	var e *Error
	if errors.As(err, &e) {
		return e.Code
	}
	return ""
}

// Status returns the HTTP status of err, or 0.
func Status(err error) int {
	var e *Error
	if errors.As(err, &e) {
		return e.Status
	}
	return 0
}

// DeviceInfo is api#/$defs/device_info.
type DeviceInfo struct {
	Name          string `json:"name"`
	Platform      string `json:"platform"` // windows | macos | linux
	ClientVersion string `json:"client_version,omitempty"`
}

// WorkspaceKey is api#/$defs/workspace_key.
type WorkspaceKey struct {
	KeyVersion int    `json:"key_version"`
	Alg        string `json:"alg"`
	KeyB64     string `json:"key_b64"`
	NotAfter   string `json:"not_after"`
}

// Grant is api#/$defs/token_grant: the answer of join and refresh.
type Grant struct {
	OrgID         string         `json:"org_id"`
	OrgUserID     string         `json:"org_user_id"`
	DisplayName   string         `json:"display_name,omitempty"`
	Department    string         `json:"department,omitempty"`
	DeviceID      string         `json:"device_id"`
	DeviceState   string         `json:"device_state"` // pending | approved
	OrgToken      string         `json:"org_token,omitempty"`
	ExpiresAt     time.Time      `json:"expires_at,omitempty"`
	RefreshToken  string         `json:"refresh_token"`
	PolicyVersion int            `json:"policy_version,omitempty"`
	WorkspaceKeys []WorkspaceKey `json:"workspace_keys,omitempty"`
}

// Instance is bot-instance.schema.json.
type Instance struct {
	InstanceID      string `json:"instance_id"`
	OrgUserID       string `json:"org_user_id"`
	Kind            string `json:"kind"` // cloud | device
	DeviceID        string `json:"device_id,omitempty"`
	DisplayName     string `json:"display_name,omitempty"`
	State           string `json:"state"` // active | standby | unreachable
	LastSeen        string `json:"last_seen"`
	LeaseGeneration int    `json:"lease_generation,omitempty"`
}

// Policy is policy.schema.json (PolicySnapshot); Rules is kept raw.
type Policy struct {
	PolicyVersion int             `json:"policy_version"`
	OrgID         string          `json:"org_id"`
	OrgUserID     string          `json:"org_user_id,omitempty"`
	Department    string          `json:"department,omitempty"`
	IssuedAt      string          `json:"issued_at"`
	Rules         json.RawMessage `json:"rules"`
	// MemberClaimKeys check member claims (API 1.12.0); none from an
	// older Cloister.
	MemberClaimKeys []string `json:"member_claim_keys,omitempty"`
}

// ClaimGrant is api#/$defs/member_claim_grant.
type ClaimGrant struct {
	Claim     string    `json:"claim"`
	ExpiresAt time.Time `json:"expires_at"`
}

func (c *Client) http() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return &http.Client{Timeout: 30 * time.Second}
}

func (c *Client) botURL() string {
	if c.BotURL != "" {
		return c.BotURL
	}
	return c.AccessURL
}

func join(base, path string) string { return strings.TrimRight(base, "/") + path }

// do sends one JSON request. out may be nil; a 204 or 304 leaves it alone.
// It returns the status.
func (c *Client) do(ctx context.Context, method, u, token string, hdr map[string]string, body, out any) (int, error) {
	st, _, err := c.doHeader(ctx, method, u, token, hdr, body, out)
	return st, err
}

// doHeader is do that also answers the response headers.
func (c *Client) doHeader(ctx context.Context, method, u, token string, hdr map[string]string, body, out any) (int, http.Header, error) {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, rd)
	if err != nil {
		return 0, nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	res, err := c.http().Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer res.Body.Close()
	b, err := io.ReadAll(io.LimitReader(res.Body, 8<<20))
	if err != nil {
		return res.StatusCode, res.Header, err
	}
	if res.StatusCode >= 300 && res.StatusCode != http.StatusNotModified {
		return res.StatusCode, res.Header, decodeError(res.StatusCode, b)
	}
	if out != nil && len(b) > 0 && res.StatusCode != http.StatusNoContent && res.StatusCode != http.StatusNotModified {
		if err := json.Unmarshal(b, out); err != nil {
			return res.StatusCode, res.Header, fmt.Errorf("%s %s: %w", method, u, err)
		}
	}
	return res.StatusCode, res.Header, nil
}

func decodeError(status int, b []byte) *Error {
	e := &Error{Status: status}
	if json.Unmarshal(b, e) != nil || e.Code == "" {
		e.Code, e.Message = http.StatusText(status), strings.TrimSpace(string(b))
	}
	return e
}

// AuthorizeURL is where the user signs in with WeCom (QR code by default).
// WeCom comes back to redirectURI?code=&state=; redirectURI must be a
// loopback address or alcove://.
func (c *Client) AuthorizeURL(redirectURI, state string) string {
	q := url.Values{"redirect_uri": {redirectURI}, "state": {state}, "mode": {"qr"}}
	return join(c.AccessURL, "/v1/access/wecom/authorize?"+q.Encode())
}

// Join trades a WeCom code for a device registration.
func (c *Client) Join(ctx context.Context, code, state string, dev DeviceInfo) (Grant, error) {
	var g Grant
	_, err := c.do(ctx, "POST", join(c.AccessURL, "/v1/access/join"), "", nil, map[string]any{"code": code, "state": state, "device": dev}, &g)
	return g, err
}

// JoinInvite trades an invite code the organization's admin handed out
// (Cloister API 1.8.0) for a device registration: the way in for an
// organization without WeCom sign-in.
func (c *Client) JoinInvite(ctx context.Context, inviteCode string, dev DeviceInfo) (Grant, error) {
	var g Grant
	_, err := c.do(ctx, "POST", join(c.AccessURL, "/v1/access/join"), "", nil, map[string]any{"invite_code": inviteCode, "device": dev}, &g)
	return g, err
}

// MeshIdentity is an Alcove's mesh identity as join_request carries it.
type MeshIdentity struct {
	DeviceID  string `json:"device_id"`
	PublicKey string `json:"public_key"`
}

// JoinEnrollment trades an enrollment code one of the member's approved
// devices opened for this Alcove (API 1.15.0) for a registration that is
// approved at once. mesh must be the identity the code was opened for.
func (c *Client) JoinEnrollment(ctx context.Context, code string, mesh MeshIdentity, dev DeviceInfo) (Grant, error) {
	var g Grant
	_, err := c.do(ctx, "POST", join(c.AccessURL, "/v1/access/join"), "", nil, map[string]any{"enrollment_code": code, "mesh": mesh, "device": dev}, &g)
	return g, err
}

// Enrollment is a device enrollment code (API 1.15.0).
type Enrollment struct {
	EnrollmentCode string    `json:"enrollment_code"`
	ExpiresAt      time.Time `json:"expires_at"`
}

// DeviceEnrollment has this approved device vouch for another Alcove of
// the same member: 409 mesh_binding_conflict when that Alcove already is
// one of the organisation's devices.
func (c *Client) DeviceEnrollment(ctx context.Context, token, meshDeviceID, meshPublicKey, name string) (Enrollment, error) {
	var e Enrollment
	body := map[string]string{"mesh_device_id": meshDeviceID, "mesh_public_key": meshPublicKey}
	if name != "" {
		body["name"] = name
	}
	_, err := c.do(ctx, "POST", join(c.AccessURL, "/v1/access/device-enrollments"), token, nil, body, &e)
	return e, err
}

// ForgeCredential is the member's Gitea access for this device.
type ForgeCredential struct {
	BaseURL string `json:"base_url"`
	Login   string `json:"login"`
	Token   string `json:"token"`
	// Kind is "provisioned" (a device token on an account Cloister made)
	// or "oauth" (a short-lived token for an account the member bound,
	// good until ExpiresAt); servers before API 1.16.0 leave both out.
	Kind      string    `json:"kind,omitempty"`
	ExpiresAt time.Time `json:"expires_at,omitzero"`
}

// ForgeCredential asks for this device's Gitea token (API 1.15.0): 404
// not_found without Gitea, 409 forge_not_ready while the account is being
// made, 409 forge_binding_required when the member has to bind their
// account or ask for a new one (1.16.0), 502 forge_unavailable when Gitea
// fails.
func (c *Client) ForgeCredential(ctx context.Context, token string) (ForgeCredential, error) {
	var f ForgeCredential
	_, err := c.do(ctx, "POST", join(c.AccessURL, "/v1/access/forge-credential"), token, nil, nil, &f)
	return f, err
}

// ForgeBinding is where the member's browser authorizes their Gitea account
// for the organisation (API 1.16.0).
type ForgeBinding struct {
	URL       string    `json:"url"`
	ExpiresAt time.Time `json:"expires_at"`
}

// StartForgeBinding starts binding the Gitea account the member already
// has: the member opens URL, signs in to Gitea and confirms on Cloister's
// page; then this device hears forge.updated. 404 when the organisation
// has no Gitea OAuth app.
func (c *Client) StartForgeBinding(ctx context.Context, token string) (ForgeBinding, error) {
	var b ForgeBinding
	_, err := c.do(ctx, "POST", join(c.AccessURL, "/v1/access/forge-binding"), token, nil, nil, &b)
	return b, err
}

// ForgeAccount has Cloister make the member a Gitea account of their own
// (API 1.16.0), with a suffixed name when Gitea has one by theirs.
func (c *Client) ForgeAccount(ctx context.Context, token string) error {
	_, err := c.do(ctx, "POST", join(c.AccessURL, "/v1/access/forge-account"), token, nil, nil, nil)
	return err
}

// Refresh rotates the refresh token. 403 device_pending while the device
// waits for approval; 401 revoked (with Wipe) once it was revoked.
func (c *Client) Refresh(ctx context.Context, refreshToken string) (Grant, error) {
	var g Grant
	_, err := c.do(ctx, "POST", join(c.AccessURL, "/v1/access/refresh"), "", nil, map[string]string{"refresh_token": refreshToken}, &g)
	return g, err
}

// Leave revokes this device.
func (c *Client) Leave(ctx context.Context, token string) error {
	_, err := c.do(ctx, "POST", join(c.AccessURL, "/v1/access/leave"), token, nil, nil, nil)
	return err
}

// Policy fetches the effective policy and its ETag; with the ETag of the
// policy held it answers changed false (304) when that is still current.
// The ETag is opaque: from API 1.12.0 it changes with the member claim key
// as well as the policy version.
func (c *Client) Policy(ctx context.Context, token, etag string) (Policy, string, bool, error) {
	var p Policy
	hdr := map[string]string{}
	if etag != "" {
		hdr["If-None-Match"] = etag
	}
	st, h, err := c.doHeader(ctx, "GET", join(c.AccessURL, "/v1/access/policy"), token, hdr, nil, &p)
	if err != nil || st == http.StatusNotModified {
		return p, etag, false, err
	}
	return p, h.Get("ETag"), true, nil
}

// MemberClaim asks for this device's member claim for the Alcove mesh
// identity given (API 1.12.0; Charter ADR 0012 design 8): 409
// mesh_binding_conflict when the device is bound to another one.
func (c *Client) MemberClaim(ctx context.Context, token, meshDeviceID, meshPublicKey string) (ClaimGrant, error) {
	var g ClaimGrant
	_, err := c.do(ctx, "POST", join(c.AccessURL, "/v1/access/member-claim"), token, nil, map[string]string{"mesh_device_id": meshDeviceID, "mesh_public_key": meshPublicKey}, &g)
	return g, err
}

// Instances lists the user's bot instances.
func (c *Client) Instances(ctx context.Context, token string) ([]Instance, error) {
	var out []Instance
	_, err := c.do(ctx, "GET", join(c.botURL(), "/v1/bot/instances"), token, nil, nil, &out)
	return out, err
}

// Register adds this device as a standby bot instance.
func (c *Client) Register(ctx context.Context, token, deviceID, name string) (Instance, error) {
	var out Instance
	_, err := c.do(ctx, "POST", join(c.botURL(), "/v1/bot/instances"), token, nil, map[string]string{"device_id": deviceID, "display_name": name}, &out)
	return out, err
}

// Activate makes an instance the bot's active environment.
func (c *Client) Activate(ctx context.Context, token, instanceID string, force bool) (Instance, error) {
	var out Instance
	body := map[string]any{}
	if force {
		body["force"] = true
	}
	_, err := c.do(ctx, "POST", join(c.botURL(), "/v1/bot/instances/"+url.PathEscape(instanceID)+"/activate"), token, nil, body, &out)
	return out, err
}

// HandedOver tells the bot host this device handed the bot over, as the
// bot.handover event handoverID asked (API 1.6.0).
func (c *Client) HandedOver(ctx context.Context, token, instanceID, handoverID string) error {
	_, err := c.do(ctx, "POST", join(c.botURL(), "/v1/bot/instances/"+url.PathEscape(instanceID)+"/handed_over"), token, nil, map[string]string{"handover_id": handoverID}, nil)
	return err
}

// Message sends what the user typed to the bot (idempotent by clientMsgID).
func (c *Client) Message(ctx context.Context, token, clientMsgID, text string) error {
	_, err := c.do(ctx, "POST", join(c.botURL(), "/v1/bot/messages"), token, nil, map[string]string{"client_msg_id": clientMsgID, "text": text}, nil)
	return err
}

// Action settles a confirm/reject/later button of an outbox message.
func (c *Client) Action(ctx context.Context, token, actionID, messageID, kind string) error {
	_, err := c.do(ctx, "POST", join(c.botURL(), "/v1/bot/actions/"+url.PathEscape(actionID)), token, nil, map[string]string{"message_id": messageID, "kind": kind}, nil)
	return err
}

// LocalTaskAnswer accepts (in a local workspace) or declines a local task;
// the first answer of any device wins (409 conflict afterwards). With
// cloudTaskID the work runs in the cloud instead (API 1.7.0): the task this
// device dispatched for the launch's Ticket, on the org workspace
// workspaceID (its Cloister id).
func (c *Client) LocalTaskAnswer(ctx context.Context, token, taskID string, accepted bool, workspaceID, cloudTaskID, reason string) error {
	body := map[string]any{"accepted": accepted}
	if workspaceID != "" {
		body["workspace_id"] = workspaceID
	}
	if cloudTaskID != "" {
		body["cloud_task_id"] = cloudTaskID
	}
	if reason != "" {
		body["reason"] = reason
	}
	_, err := c.do(ctx, "POST", join(c.botURL(), "/v1/bot/local-tasks/"+url.PathEscape(taskID)+"/answer"), token, nil, body, nil)
	return err
}

// LocalTaskUpdate reports one worker event of a task this device accepted
// (idempotent by event id).
func (c *Client) LocalTaskUpdate(ctx context.Context, token, taskID string, event map[string]any) error {
	_, err := c.do(ctx, "POST", join(c.botURL(), "/v1/bot/local-tasks/"+url.PathEscape(taskID)+"/updates"), token, nil, map[string]any{"event": event}, nil)
	return err
}

// Outbox hands this device's bot output to bot host. A turnID closes that
// turn; messages may then be empty.
func (c *Client) Outbox(ctx context.Context, token, turnID string, messages []json.RawMessage) (int, error) {
	body := map[string]any{"messages": messages}
	if messages == nil {
		body["messages"] = []json.RawMessage{}
	}
	if turnID != "" {
		body["turn_id"] = turnID
	}
	var out struct {
		Accepted int `json:"accepted"`
	}
	_, err := c.do(ctx, "POST", join(c.botURL(), "/v1/bot/outbox"), token, nil, body, &out)
	return out.Accepted, err
}

// LeaveExport describes the export a departed member may fetch (Charter
// ADR 0004): their own conversation, reminders and memory, written by
// Cloister when policy memory.on_leave is export_then_destroy.
type LeaveExport struct {
	OrgUserID    string `json:"org_user_id"`
	CreatedAt    string `json:"created_at"`
	HasWorkspace bool   `json:"has_workspace"`
}

// download posts the refresh token to path and copies the answer's body to
// w. The org_token of a departed member is dead; the last refresh token of
// a device the departure revoked is the only credential these endpoints
// take. 404 (code not_found): no export for this device, or not yet; 401:
// the token is unknown or was used. The answer can be large and the link
// slow, so this goes through the client without a timeout: ctx bounds it.
func (c *Client) download(ctx context.Context, path, refreshToken string, w io.Writer) error {
	b, _ := json.Marshal(map[string]string{"refresh_token": refreshToken})
	req, err := http.NewRequestWithContext(ctx, "POST", join(c.AccessURL, path), bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	hc := c.StreamHTTP
	if hc == nil {
		hc = &http.Client{}
	}
	res, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
		return decodeError(res.StatusCode, b)
	}
	_, err = io.Copy(w, res.Body)
	return err
}

// Export copies the departed member's export (JSON) to w.
func (c *Client) Export(ctx context.Context, refreshToken string, w io.Writer) error {
	return c.download(ctx, "/v1/access/export", refreshToken, w)
}

// ExportWorkspace copies the bot workspace of that export (a gzip tar of
// the engine's database and its dsh home) to w.
func (c *Client) ExportWorkspace(ctx context.Context, refreshToken string, w io.Writer) error {
	return c.download(ctx, "/v1/access/export/workspace", refreshToken, w)
}

// BoardSession obtains only the host's session cookie, without following redirects.
func (c *Client) BoardSession(ctx context.Context, token string) (string, error) {
	client := *c.http()
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	client.Jar = nil
	local := Client{HTTP: &client}
	status, headers, err := local.doHeader(ctx, http.MethodPost, join(c.AccessURL, "/v1/project/web/device-session"), token, nil, nil, nil)
	if err != nil {
		return "", err
	}
	if status == http.StatusNoContent {
		for _, cookie := range (&http.Response{Header: headers}).Cookies() {
			if cookie.Name == "cloister_board" && cookie.HttpOnly && cookie.Value != "" && (!cookie.Secure || strings.HasPrefix(c.AccessURL, "https://")) {
				return cookie.Value, nil
			}
		}
	}
	return "", errors.New("missing board session")
}

package cloister

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

// Org workspaces, sync, leases and cloud tasks (Cloister API v1 >= 1.2).
// /v1/sync/* and /v1/leases/* go to SyncURL, /v1/tasks/* to BotURL (bot
// host serves the public task endpoints); both default to AccessURL.

// OrgWorkspace is api#/$defs/org_workspace.
type OrgWorkspace struct {
	WorkspaceID    string `json:"workspace_id"`
	Name           string `json:"name"`
	DataClass      string `json:"data_class"`
	LatestRevision int    `json:"latest_revision"`
}

// GatewayGrant is api#/$defs/gateway_token_grant.
type GatewayGrant struct {
	GatewayToken string    `json:"gateway_token"`
	ExpiresAt    time.Time `json:"expires_at"`
	GatewayURL   string    `json:"gateway_url,omitempty"`
	WorkspaceID  string    `json:"workspace_id"`
	DataClass    string    `json:"data_class"`
}

// Holder is lease.schema.json#/properties/holder.
type Holder struct {
	Kind string `json:"kind"` // device | task | cloud_bot
	ID   string `json:"id"`
}

// Lease is lease.schema.json; LeaseToken only reaches the holder.
type Lease struct {
	Resource   string    `json:"resource"`
	LeaseToken string    `json:"lease_token,omitempty"`
	Generation int       `json:"generation"`
	Holder     Holder    `json:"holder"`
	State      string    `json:"state"` // held | released | expired | reclaimed
	ExpiresAt  time.Time `json:"expires_at"`
	TTLS       int       `json:"ttl_s"`
}

// Entry is sync-object#/$defs/manifest_entry.
type Entry struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
	Mode   int    `json:"mode,omitempty"`
}

// Revision is sync-object#/$defs/revision.
type Revision struct {
	WorkspaceID string  `json:"workspace_id"`
	Revision    int     `json:"revision"`
	Parent      int     `json:"parent"`
	Author      Holder  `json:"author"`
	Entries     []Entry `json:"entries"`
}

// TaskRequest is api#/$defs/task_request.
type CloudEnvironment struct {
	ModelSource   string `json:"model_source,omitempty"`
	DeviceChannel string `json:"device_channel,omitempty"`
	Name          string `json:"name"`
	CPU           int    `json:"cpu"`
	MemoryGiB     int    `json:"memory_gib"`
	Runtime       string `json:"runtime"`
	Model         string `json:"model"`
	Effort        string `json:"effort"`
}

type TaskRequest struct {
	CloudEnvironment *CloudEnvironment `json:"cloud_environment,omitempty"`
	WorkspaceID      string            `json:"workspace_id"`
	Revision         int               `json:"revision"`
	LeaseToken       string            `json:"lease_token,omitempty"`
	TicketID         string            `json:"ticket_id,omitempty"` // the bot's Ticket, for a task it asked for (API 1.7.0)
	Prompt           string            `json:"prompt"`
	Tier             string            `json:"tier"`
	MandateRef       map[string]any    `json:"mandate_ref"`
	DataClass        string            `json:"data_class"`
}

// TaskState is api#/$defs/task_state.
type TaskState struct {
	TaskID       string `json:"task_id"`
	WorkspaceID  string `json:"workspace_id"`
	State        string `json:"state"` // pending | running | paused | finished | failed | cancelled
	Tier         string `json:"tier,omitempty"`
	SnapshotID   string `json:"snapshot_id,omitempty"`
	LastEventSeq int    `json:"last_event_seq"`
}

// TaskEvent is event.schema.json.
type TaskEvent struct {
	TaskID   string `json:"task_id"`
	Seq      int    `json:"seq"`
	TS       string `json:"ts"`
	Type     string `json:"type"`
	Summary  string `json:"summary"`
	Approval *struct {
		ApprovalID string `json:"approval_id"`
		Action     string `json:"action"`
		Detail     string `json:"detail,omitempty"`
	} `json:"approval,omitempty"`
	Question *struct {
		QuestionID string   `json:"question_id"`
		Prompt     string   `json:"prompt"`
		Options    []string `json:"options,omitempty"`
	} `json:"question,omitempty"`
	Error *struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

func (c *Client) syncURL() string {
	if c.SyncURL != "" {
		return c.SyncURL
	}
	return c.AccessURL
}

func pe(s string) string { return url.PathEscape(s) }

// Workspaces lists the user's registered org workspaces.
func (c *Client) Workspaces(ctx context.Context, token string) ([]OrgWorkspace, error) {
	var out []OrgWorkspace
	_, err := c.do(ctx, "GET", join(c.syncURL(), "/v1/sync/workspaces"), token, nil, nil, &out)
	return out, err
}

// PutWorkspace registers an org workspace or renames it; data_class can only
// go up (403 otherwise).
func (c *Client) PutWorkspace(ctx context.Context, token, id, name, dataClass string) (OrgWorkspace, error) {
	var out OrgWorkspace
	_, err := c.do(ctx, "PUT", join(c.syncURL(), "/v1/sync/workspaces/"+pe(id)), token, nil, map[string]string{"name": name, "data_class": dataClass}, &out)
	return out, err
}

// GatewayToken gets a device-scoped gateway_token for running the workspace
// here: 404 unregistered, 403 when policy keeps org workspaces off devices.
func (c *Client) GatewayToken(ctx context.Context, token, workspaceID string) (GatewayGrant, error) {
	var out GatewayGrant
	_, err := c.do(ctx, "POST", join(c.AccessURL, "/v1/access/gateway-token"), token, nil, map[string]string{"workspace_id": workspaceID}, &out)
	return out, err
}

// BotGatewayToken gets a device-scoped gateway_token for the member's daily
// bot engine here (403 when policy keeps the organisation's work off
// devices). The grant has no workspace.
func (c *Client) BotGatewayToken(ctx context.Context, token string) (GatewayGrant, error) {
	var out GatewayGrant
	_, err := c.do(ctx, "POST", join(c.AccessURL, "/v1/access/bot-gateway-token"), token, nil, map[string]string{}, &out)
	return out, err
}

// AcquireLease takes resource for this device (409 lease_conflict when held).
func (c *Client) AcquireLease(ctx context.Context, token, resource, deviceID string) (Lease, error) {
	var out Lease
	_, err := c.do(ctx, "POST", join(c.syncURL(), "/v1/leases/"+pe(resource)+"/acquire"), token, nil, map[string]any{"holder": Holder{Kind: "device", ID: deviceID}}, &out)
	return out, err
}

// RenewLease extends a held lease.
func (c *Client) RenewLease(ctx context.Context, token, resource, leaseToken string) (Lease, error) {
	var out Lease
	_, err := c.do(ctx, "POST", join(c.syncURL(), "/v1/leases/"+pe(resource)+"/renew"), token, nil, map[string]string{"lease_token": leaseToken}, &out)
	return out, err
}

// ReleaseLease gives a lease up.
func (c *Client) ReleaseLease(ctx context.Context, token, resource, leaseToken string) error {
	_, err := c.do(ctx, "POST", join(c.syncURL(), "/v1/leases/"+pe(resource)+"/release"), token, nil, map[string]string{"lease_token": leaseToken}, nil)
	return err
}

// BotChange is a row change of the member's bot workspace as the change
// stream takes it (api#/$defs/bot_change, without the fields the server
// sets).
type BotChange struct {
	Table          string          `json:"table"`
	PK             json.RawMessage `json:"pk"`
	Op             string          `json:"op"`
	Row            json.RawMessage `json:"row,omitempty"`
	OriginInstance string          `json:"origin_instance"`
	At             string          `json:"at"`
}

// PushBotChanges appends changes to the bot workspace's change stream with
// the bot lease. Conflicts are the changes the stream did not take because
// leaseToken does not hold the lease (anything but inserts into append-only
// tables).
func (c *Client) PushBotChanges(ctx context.Context, token, leaseToken string, changes []BotChange) (conflicts []json.RawMessage, err error) {
	if leaseToken == "" {
		leaseToken = "none"
	}
	var out struct {
		Conflicts []json.RawMessage `json:"conflicts"`
	}
	_, err = c.do(ctx, "POST", join(c.syncURL(), "/v1/sync/bot/changes"), token, nil, map[string]any{"lease_token": leaseToken, "changes": changes}, &out)
	return out.Conflicts, err
}

// BotChanges reads the bot workspace's change stream after seq, oldest
// first (at most limit, ≤ 1000).
func (c *Client) BotChanges(ctx context.Context, token string, after int64, limit int) (changes []json.RawMessage, lastSeq int64, err error) {
	var out struct {
		Changes []json.RawMessage `json:"changes"`
		LastSeq int64             `json:"last_seq"`
	}
	_, err = c.do(ctx, "GET", join(c.syncURL(), "/v1/sync/bot/changes?after="+strconv.FormatInt(after, 10)+"&limit="+strconv.Itoa(limit)), token, nil, nil, &out)
	return out.Changes, out.LastSeq, err
}

// PushBotLog appends events (the bot main Session's, each with its seq) to
// the bot's conversation log at offset, with the bot lease, and returns the
// log's length. 409 offset_conflict when the log is not offset long (Current
// carries {length}), 409 lease_conflict when leaseToken does not hold the
// lease.
func (c *Client) PushBotLog(ctx context.Context, token, leaseToken string, offset int64, events []json.RawMessage) (length int64, err error) {
	if leaseToken == "" {
		leaseToken = "none"
	}
	var out struct {
		Length int64 `json:"length"`
	}
	_, err = c.do(ctx, "POST", join(c.syncURL(), "/v1/sync/bot/log"), token, nil, map[string]any{"lease_token": leaseToken, "offset": offset, "events": events}, &out)
	return out.Length, err
}

// BotLog reads the bot's conversation log from offset (at most limit
// events, ≤ 1000, and a page bounded by size), and its length.
func (c *Client) BotLog(ctx context.Context, token string, offset int64, limit int) (events []json.RawMessage, length int64, err error) {
	var out struct {
		Events []json.RawMessage `json:"events"`
		Length int64             `json:"length"`
	}
	_, err = c.do(ctx, "GET", join(c.syncURL(), "/v1/sync/bot/log?offset="+strconv.FormatInt(offset, 10)+"&limit="+strconv.Itoa(limit)), token, nil, nil, &out)
	return out.Events, out.Length, err
}

// MissingBlobs returns which of shas the server does not have (≤ 1000).
func (c *Client) MissingBlobs(ctx context.Context, token string, shas []string) ([]string, error) {
	var out struct {
		Missing []string `json:"missing"`
	}
	_, err := c.do(ctx, "POST", join(c.syncURL(), "/v1/sync/blobs/missing"), token, nil, map[string]any{"sha256": shas}, &out)
	return out.Missing, err
}

// PutBlob uploads one content-addressed blob.
func (c *Client) PutBlob(ctx context.Context, token, sha string, data []byte) error {
	req, err := http.NewRequestWithContext(ctx, "PUT", join(c.syncURL(), "/v1/sync/blobs/"+sha), bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("Authorization", "Bearer "+token)
	return c.raw(req, nil)
}

// GetBlob downloads a blob and checks its digest.
func (c *Client) GetBlob(ctx context.Context, token, sha string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", join(c.syncURL(), "/v1/sync/blobs/"+sha), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	var b []byte
	if err := c.raw(req, &b); err != nil {
		return nil, err
	}
	sum := sha256.Sum256(b)
	if hex.EncodeToString(sum[:]) != sha {
		return nil, fmt.Errorf("blob %s: digest mismatch", sha)
	}
	return b, nil
}

// raw sends req and, with out, reads the body (blobs: up to 1 GiB).
func (c *Client) raw(req *http.Request, out *[]byte) error {
	res, err := c.blobHTTP().Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode >= 300 {
		b, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
		return decodeError(res.StatusCode, b)
	}
	if out != nil {
		*out, err = io.ReadAll(io.LimitReader(res.Body, 1<<30))
	}
	return err
}

func (c *Client) blobHTTP() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return &http.Client{Timeout: 10 * time.Minute}
}

// Commit records a new revision (parent must be the latest: 409
// revision_conflict otherwise; 409 lease_conflict for a stale token).
func (c *Client) Commit(ctx context.Context, token, workspaceID, leaseToken string, parent int, entries []Entry) (Revision, error) {
	var out Revision
	if entries == nil {
		entries = []Entry{}
	}
	_, err := c.do(ctx, "POST", join(c.syncURL(), "/v1/sync/workspaces/"+pe(workspaceID)+"/revisions"), token, nil,
		map[string]any{"lease_token": leaseToken, "parent": parent, "entries": entries}, &out)
	return out, err
}

// GetRevision reads revision n, or the latest with n <= 0 (404 when none).
func (c *Client) GetRevision(ctx context.Context, token, workspaceID string, n int) (Revision, error) {
	which := "latest"
	if n > 0 {
		which = strconv.Itoa(n)
	}
	var out Revision
	_, err := c.do(ctx, "GET", join(c.syncURL(), "/v1/sync/workspaces/"+pe(workspaceID)+"/revisions/"+which), token, nil, nil, &out)
	return out, err
}

// CreateTask dispatches a cloud task; the lease moves to the task.
func (c *Client) CreateTask(ctx context.Context, token string, r TaskRequest) (TaskState, error) {
	var out TaskState
	_, err := c.do(ctx, "POST", join(c.botURL(), "/v1/tasks"), token, nil, r, &out)
	return out, err
}

// Task reads a task's state.
func (c *Client) Task(ctx context.Context, token, taskID string) (TaskState, error) {
	var out TaskState
	_, err := c.do(ctx, "GET", join(c.botURL(), "/v1/tasks/"+pe(taskID)), token, nil, nil, &out)
	return out, err
}

// TaskEvents lists a task's events after seq.
func (c *Client) TaskEvents(ctx context.Context, token, taskID string, after int) ([]TaskEvent, error) {
	var out []TaskEvent
	_, err := c.do(ctx, "GET", join(c.botURL(), "/v1/tasks/"+pe(taskID)+"/events?after="+strconv.Itoa(after)), token, nil, nil, &out)
	return out, err
}

// TaskControl is pause, resume or cancel (body may be nil).
func (c *Client) TaskControl(ctx context.Context, token, taskID, op string, body any) error {
	if body == nil {
		body = map[string]any{}
	}
	_, err := c.do(ctx, "POST", join(c.botURL(), "/v1/tasks/"+pe(taskID)+"/"+op), token, nil, body, nil)
	return err
}

// ProjectRevision reads revision n (0: the latest) of a project's workspace,
// whose id is the project's (ADR 0008); 404 while it has none.
func (c *Client) ProjectRevision(ctx context.Context, token, project string, n int) (Revision, error) {
	which := "latest"
	if n > 0 {
		which = strconv.Itoa(n)
	}
	var out Revision
	_, err := c.do(ctx, "GET", join(c.syncURL(), projectRevisionPath(project, which)), token, nil, nil, &out)
	return out, err
}

// ProjectWorkspaceFile downloads one file of revision n of a project's workspace.
func (c *Client) ProjectWorkspaceFile(ctx context.Context, token, project string, n int, path, sha string) ([]byte, error) {
	u := join(c.syncURL(), projectRevisionPath(project, strconv.Itoa(n))+"/file") + "?path=" + url.QueryEscape(path)
	req, err := http.NewRequestWithContext(ctx, "GET", u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	var b []byte
	if err := c.raw(req, &b); err != nil {
		return nil, err
	}
	if sum := sha256.Sum256(b); hex.EncodeToString(sum[:]) != sha {
		return nil, fmt.Errorf("%s: digest mismatch", path)
	}
	return b, nil
}

func projectRevisionPath(project, which string) string {
	return "/v1/sync/projects/" + pe(project) + "/workspaces/" + pe(project) + "/revisions/" + which
}

// FileDelivery proposes entries, built on revision parent of the project's
// workspace, as the file Issue's delivery; the blobs must be the member's
// own in sync. It answers the proposal id the engine's deliverable carries.
func (c *Client) FileDelivery(ctx context.Context, token, project, issue string, parent int, entries []Entry) (string, error) {
	var out struct {
		Revision string `json:"revision"`
	}
	err := c.ProjectMutation(ctx, token, "POST", map[string]any{"entries": entries, "parent": parent}, &out, project, "issues", issue, "file-delivery")
	if err == nil && out.Revision == "" {
		err = fmt.Errorf("file-delivery answered no revision")
	}
	return out.Revision, err
}

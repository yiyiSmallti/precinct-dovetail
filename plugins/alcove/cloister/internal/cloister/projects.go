package cloister

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
)

type Project struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Role      string `json:"role"`
	AutoMerge bool   `json:"auto_merge"`
}

type ProjectBoard struct {
	ViewerID   string          `json:"viewer_id"`
	Assignable []string        `json:"assignable"`
	Issues     []Issue         `json:"issues"`
	Members    []ProjectMember `json:"members"`
	Deliveries []Delivery      `json:"deliveries"`
	Load       []ProjectLoad   `json:"load"`
	Events     []IssueEvent    `json:"events"`
	Repos      []ProjectRepo   `json:"repos"`
}

type ProjectRepo struct {
	Repo     string `json:"repo"`
	Reviewer string `json:"reviewer"`
}

type Issue struct {
	ID         string `json:"id"`
	Creator    string `json:"creator"`
	Parent     string `json:"parent"`
	ProposedBy string `json:"proposed_by"`
	Assignee   string `json:"assignee"`
	Title      string `json:"title"`
	Body       string `json:"body"`
	Kind       string `json:"kind"`
	Review     bool   `json:"review"`
	Repo       string `json:"repo"`
	State      string `json:"state"`
	Generation int    `json:"generation"`
	TicketID   string `json:"ticket_id"`
	Anomaly    string `json:"anomaly"`
	UpdatedAt  string `json:"updated_at"`
}

type ProjectMember struct {
	UserID      string `json:"user_id"`
	DisplayName string `json:"display_name"`
	Role        string `json:"role"`
}

type Delivery struct {
	ID         string            `json:"id"`
	IssueID    string            `json:"issue_id"`
	Generation int               `json:"generation"`
	Round      int               `json:"round"`
	Kind       string            `json:"kind"`
	Reference  DeliveryReference `json:"reference"`
	State      string            `json:"state"`
	CI         string            `json:"ci"`
}

type DeliveryReference struct {
	Text       string   `json:"text"`
	Sources    []string `json:"sources"`
	Note       string   `json:"note"`
	Paths      []string `json:"paths"`
	ProposalID string   `json:"proposal_id"`
	Repo       string   `json:"repo"`
	Branch     string   `json:"branch"`
	PR         int      `json:"pr"`
	URL        string   `json:"url"`
	SHA        string   `json:"sha"`
}

type ProjectDiff struct {
	Parent   int        `json:"parent"`
	Revision *int       `json:"revision"`
	Files    []DiffFile `json:"files"`
}

type DiffFile struct {
	Path   string     `json:"path"`
	Change string     `json:"change"`
	Before *DiffEntry `json:"before"`
	After  *DiffEntry `json:"after"`
	Lines  []DiffLine `json:"lines"`
}

type DiffEntry struct {
	Size int64 `json:"size"`
}

type DiffLine struct {
	Op   string `json:"op"`
	Line string `json:"line"`
}

type ProjectLoad struct {
	UserID string `json:"user_id"`
	Count  int    `json:"count"`
}

type IssueEvent struct {
	ID      string          `json:"id"`
	IssueID string          `json:"issue_id"`
	Event   string          `json:"event"`
	Actor   string          `json:"actor"`
	State   string          `json:"state"`
	Detail  json.RawMessage `json:"detail"`
	At      string          `json:"at"`
}

func (c *Client) projectPath(parts ...string) string {
	base := c.ProjectURL
	if base == "" {
		base = c.AccessURL
	}
	path := "/v1/projects"
	for _, part := range parts {
		path += "/" + url.PathEscape(part)
	}
	return join(base, path)
}

func (c *Client) Projects(ctx context.Context, token string) ([]Project, error) {
	var out struct {
		Projects []Project `json:"projects"`
	}
	_, err := c.do(ctx, "GET", c.projectPath(), token, nil, nil, &out)
	return out.Projects, err
}

func (c *Client) ProjectBoard(ctx context.Context, token, id string) (ProjectBoard, error) {
	var out ProjectBoard
	_, err := c.do(ctx, "GET", c.projectPath(id, "board"), token, nil, nil, &out)
	return out, err
}

func (c *Client) IndexCapability(ctx context.Context, token string, params json.RawMessage) (json.RawMessage, error) {
	base := c.ProjectURL
	if base == "" {
		base = c.AccessURL
	}
	var result json.RawMessage
	_, err := c.do(ctx, "POST", join(base, "/v1/project/index-capabilities"), token, nil, params, &result)
	return result, err
}

func (c *Client) ProjectMutation(ctx context.Context, token, method string, body, out any, path ...string) error {
	_, err := c.do(ctx, method, c.projectPath(path...), token, nil, body, out)
	return err
}

func (c *Client) AckProjectCommand(ctx context.Context, token string, command *ProjectCommand) error {
	path := "/v1/bot/project/commands/" + url.PathEscape(command.EventID) + "/ack"
	body := map[string]string{"turn_id": command.TurnID}
	_, err := c.do(ctx, "POST", join(c.botURL(), path), token, nil, body, nil)
	return err
}

func (c *Client) ProjectTask(ctx context.Context, token, operation string, params json.RawMessage) (json.RawMessage, error) {
	path := "/v1/bot/project/tasks"
	if operation != "launch" {
		path += "/" + operation
	}
	var result json.RawMessage
	_, err := c.do(ctx, "POST", join(c.botURL(), path), token, nil, params, &result)
	return result, err
}

func (c *Client) ProjectTaskUpdates(ctx context.Context, token string) ([]json.RawMessage, error) {
	var out struct {
		Updates []json.RawMessage `json:"updates"`
	}
	_, err := c.do(ctx, "GET", join(c.botURL(), "/v1/bot/project/tasks/updates"), token, nil, nil, &out)
	return out.Updates, err
}

func (c *Client) ProjectDiff(ctx context.Context, token, project, delivery string) (ProjectDiff, error) {
	var out ProjectDiff
	_, err := c.do(ctx, "GET", c.projectPath(project, "deliveries", delivery, "diff"), token, nil, nil, &out)
	return out, err
}

func (c *Client) ProjectFile(ctx context.Context, token, project, delivery, side, path string, size int64, dst io.Writer) error {
	query := url.Values{"side": {side}, "path": {path}}
	req, err := http.NewRequestWithContext(ctx, "GET", c.projectPath(project, "deliveries", delivery, "file")+"?"+query.Encode(), nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	res, err := c.http().Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(res.Body, 1<<16))
		return decodeError(res.StatusCode, b)
	}
	n, err := io.Copy(dst, io.LimitReader(res.Body, size+1))
	if err == nil && n != size {
		err = errors.New("文件长度与交付单不一致")
	}
	return err
}

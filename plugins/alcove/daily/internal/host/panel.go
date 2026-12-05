package host

import (
	"context"
	"encoding/json"
	"time"
	"unicode/utf8"
)

// The task panel (ADR 0008): the engine reports every ticket change
// (ticket.changed, capability tickets) and the host pushes each as a row of
// Alcove's task panel (tasks.upsert, task_source). The panel never keeps a
// plan of its own: what the person edits comes back as plan.update for the
// engine, whose answer decides.

// TicketChanged is the engine's ticket.changed payload.
type TicketChanged struct {
	ID       string `json:"id"`
	Parent   string `json:"parent,omitempty"`
	Order    int    `json:"order,omitempty"`
	Title    string `json:"title"`
	State    string `json:"state"` // proposed | planning | awaiting_start | queued | running | waiting | done | failed | cancelled
	Executor string `json:"executor,omitempty"`
	Worktree *struct {
		Name  string `json:"name"`
		Reuse string `json:"reuse,omitempty"`
	} `json:"worktree,omitempty"`
	Workspace  string `json:"workspace,omitempty"`
	Assignment *struct {
		ID    string `json:"id"`
		State string `json:"state"`
	} `json:"assignment,omitempty"`
	Deliverable json.RawMessage `json:"deliverable,omitempty"`
	At          string          `json:"at"`
}

// PanelTask is one row of Alcove's task panel.
type PanelTask struct {
	ID          string            `json:"id"`
	ParentID    string            `json:"parentId,omitempty"`
	Title       string            `json:"title"`
	State       string            `json:"state"`
	Origin      string            `json:"origin"`
	WorkspaceID string            `json:"workspaceId,omitempty"`
	Worktree    string            `json:"worktree,omitempty"`
	Executor    string            `json:"executor,omitempty"`
	Order       int               `json:"order,omitempty"`
	Editable    bool              `json:"editable,omitempty"`
	Deliverable *PanelDeliverable `json:"deliverable,omitempty"`
	Actions     []PanelAction     `json:"actions,omitempty"`
}

// PanelAction is a button on a panel row.
type PanelAction struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	Style string `json:"style,omitempty"`
}

// PanelDeliverable is what a finished row produced.
type PanelDeliverable struct {
	Kind    string `json:"kind"`
	Summary string `json:"summary"`
	URL     string `json:"url,omitempty"`
}

// ExecutorInfo is one executor of the host.hello handshake.
type ExecutorInfo struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	Kind  string `json:"kind"`
	Mode  string `json:"mode,omitempty"`
}

// terminal panel states; archived rows are removed after retention.
func panelTerminal(state string) bool {
	return state == "done" || state == "failed" || state == "cancelled"
}

// panelOf maps one ticket.changed onto its panel row (F-3/F-4/F-5): the
// state passes through already mapped by the engine; the workspace is the
// task's own from the host's records; awaiting_start rows carry 开工/退回;
// children not yet terminal are editable.
func (h *Host) panelOf(t TicketChanged) PanelTask {
	row := PanelTask{
		ID:       t.ID,
		ParentID: t.Parent,
		Order:    t.Order,
		Title:    t.Title,
		State:    t.State,
		Origin:   "daily",
		Executor: t.Executor,
	}
	if t.Worktree != nil {
		row.Worktree = t.Worktree.Name
	}
	h.mu.Lock()
	for _, task := range h.st.Tasks {
		if task.TicketID == t.ID && task.Workspace != "" {
			row.WorkspaceID = task.Workspace
			break
		}
	}
	h.mu.Unlock()
	if t.State == "awaiting_start" && t.Parent == "" {
		row.Actions = []PanelAction{
			{ID: "start", Label: "开工", Style: "primary"},
			{ID: "return", Label: "退回", Style: "danger"},
		}
	}
	// Children not yet terminal are editable (executor reassignment, cancel).
	if t.Parent != "" && !panelTerminal(t.State) {
		row.Editable = true
	}
	if len(t.Deliverable) > 0 && string(t.Deliverable) != "null" {
		row.Deliverable = panelDeliverable(t.Deliverable)
	}
	return row
}

// panelDeliverable maps the engine's deliverable onto the panel's kinds
// (F-3): code → pr (url when present), file with revision → revision,
// file → files, answer → text. Summary is always set.
func panelDeliverable(raw json.RawMessage) *PanelDeliverable {
	var d struct {
		Kind     string   `json:"kind"`
		Paths    []string `json:"paths,omitempty"`
		Note     string   `json:"note,omitempty"`
		Revision string   `json:"revision,omitempty"`
		Repo     string   `json:"repo,omitempty"`
		Branch   string   `json:"branch,omitempty"`
		PR       int      `json:"pr,omitempty"`
		URL      string   `json:"url,omitempty"`
		Text     string   `json:"text,omitempty"`
	}
	if json.Unmarshal(raw, &d) != nil {
		return nil
	}
	out := &PanelDeliverable{}
	switch d.Kind {
	case "code":
		out.Kind = "pr"
		out.Summary = d.Repo + "!" + itoa(d.PR)
		if d.URL != "" {
			out.URL = d.URL
		}
	case "file":
		if d.Revision != "" {
			out.Kind = "revision"
			out.Summary = "待定 revision " + d.Revision
		} else {
			out.Kind = "files"
			out.Summary = d.Note
			if out.Summary == "" {
				out.Summary = joinPaths(d.Paths)
			}
		}
	case "answer":
		out.Kind = "text"
		out.Summary = d.Text
	default:
		return nil
	}
	if out.Summary == "" {
		out.Summary = d.Kind
	}
	out.Summary = clipUTF8(out.Summary, 200)
	return out
}

// clipUTF8 cuts s to at most n bytes without splitting a character: a cut
// half-way through one is not UTF-8, and JSON turns it into U+FFFD.
func clipUTF8(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

func itoa(n int) string {
	if n == 0 {
		return ""
	}
	digits := []byte{}
	for n > 0 {
		digits = append([]byte{byte('0' + n%10)}, digits...)
		n /= 10
	}
	return string(digits)
}

func joinPaths(paths []string) string {
	if len(paths) == 0 {
		return ""
	}
	out := paths[0]
	for _, p := range paths[1:] {
		if len(out)+len(p) > 180 {
			out += " …"
			break
		}
		out += ", " + p
	}
	return out
}

// ticketChanged is the engine's ticket.changed notification: the row goes
// to the panel; a terminal row stays until the retention sweep removes it.
func (h *Host) ticketChanged(raw json.RawMessage) {
	if h.cfg.UpsertPanelTask == nil {
		return
	}
	var q struct {
		Ticket TicketChanged `json:"ticket"`
	}
	if json.Unmarshal(raw, &q) != nil || q.Ticket.ID == "" {
		return
	}
	h.mu.Lock()
	if h.panelTickets == nil {
		h.panelTickets = make(map[string]string)
	}
	h.panelTickets[q.Ticket.ID] = q.Ticket.Parent
	h.mu.Unlock()
	row := h.panelOf(q.Ticket)
	ctx, cancel := context.WithTimeout(h.ctx, 15*time.Second)
	defer cancel()
	if err := h.cfg.UpsertPanelTask(ctx, row); err != nil {
		h.logf("warn", "panel upsert %s: %v", row.ID, err)
	}
}

// PanelEdit forwards a panel edit to the engine as plan.update; the answer
// is the panel's accepted/reason. Actions from the row's buttons map to
// their change kinds.
func (h *Host) PanelEdit(id string, change map[string]any) (bool, string) {
	h.mu.Lock()
	s := h.engine
	h.mu.Unlock()
	if s == nil || !s.attached {
		return false, "the engine is not attached"
	}
	// Button actions map to plan.update change kinds.
	if action, ok := change["action"].(string); ok {
		switch action {
		case "start":
			change = map[string]any{"kind": "start"}
		case "return":
			change = map[string]any{"kind": "return"}
		default:
			change = map[string]any{"kind": action}
		}
	} else if _, typed := change["kind"]; !typed {
		// Alcove's plan edits (onTaskEdit): {executor}, {cancel: true}, {order}.
		switch {
		case change["executor"] != nil:
			change = map[string]any{"kind": "executor", "executor": change["executor"]}
		case change["cancel"] == true:
			change = map[string]any{"kind": "cancel"}
		case change["order"] != nil:
			change = map[string]any{"kind": "order", "index": change["order"]}
		}
	}
	ctx, cancel := context.WithTimeout(h.ctx, 20*time.Second)
	defer cancel()
	var out struct {
		Applied bool   `json:"applied"`
		Reason  string `json:"reason,omitempty"`
	}
	if err := s.conn.Call(ctx, "plan.update", map[string]any{"id": id, "change": change}, &out); err != nil {
		return false, err.Error()
	}
	return out.Applied, out.Reason
}

// panelSweep removes terminal rows older than the retention (7 days), as
// the rest of the panel's retention does.
func (h *Host) panelSweep() {
	if h.cfg.RemovePanelTask == nil {
		return
	}
	// Rows live in Alcove's memory only; the engine resends non-terminal
	// tickets after each handshake, so only terminal rows need sweeping,
	// and Alcove drops them with the sidecar. Nothing to do locally yet.
}

// ExecutorsChanged pushes the host's new executor list to the engine
// (executors.changed); one that is not attached gets it in its next hello.
func (h *Host) ExecutorsChanged(list []ExecutorInfo) {
	h.mu.Lock()
	s := h.engine
	h.mu.Unlock()
	if s == nil || !s.attached {
		return
	}
	ctx, cancel := context.WithTimeout(h.ctx, 10*time.Second)
	defer cancel()
	var out struct {
		Ok bool `json:"ok"`
	}
	if err := s.conn.Call(ctx, "executors.changed", map[string]any{"executors": list}, &out); err != nil {
		h.logf("warn", "executors.changed: %v", err)
	}
}

// HasPanelTicket reports which engine supplied the row, even before a worker
// launches or when a split parent has no worker of its own.
func (h *Host) HasPanelTicket(ticketID string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	_, ok := h.panelTickets[ticketID]
	return ok
}

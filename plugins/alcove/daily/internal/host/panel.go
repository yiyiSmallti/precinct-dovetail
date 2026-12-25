package host

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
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
	StartPlan string `json:"startPlan,omitempty"`
	// DoneMeans and UserWords come from the Ticket's accepted mandate
	// (cards.adopt doneMeans/userWords).
	DoneMeans string `json:"doneMeans,omitempty"`
	UserWords string `json:"userWords,omitempty"`
	ID        string `json:"id"`
	Parent    string `json:"parent,omitempty"`
	Order     int    `json:"order,omitempty"`
	Title     string `json:"title"`
	State     string `json:"state"` // proposed | planning | awaiting_start | queued | running | waiting | done | failed | cancelled
	Executor  string `json:"executor,omitempty"`
	Worktree  *struct {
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
	// Trigger is the Trigger that started the Ticket (its children share
	// it), Question its open question for a person (ADR 0012).
	Trigger  string `json:"trigger,omitempty"`
	Question string `json:"question,omitempty"`
	// Attempts are the ticket's runs, oldest first; Gates its decision
	// gates (ADR 0016).
	Attempts []TicketAttempt `json:"attempts,omitempty"`
	Gates    []TicketGate    `json:"gates,omitempty"`
}

// TicketAttempt is one run of a ticket (ADR 0016).
type TicketAttempt struct {
	ID          string `json:"id"`
	Attempt     int    `json:"attempt"`
	RetryOf     string `json:"retryOf,omitempty"`
	State       string `json:"state"`
	Executor    string `json:"executor,omitempty"`
	StartedAt   string `json:"startedAt,omitempty"`
	EndedAt     string `json:"endedAt,omitempty"`
	EndedReason string `json:"endedReason,omitempty"`
	Report      *struct {
		State   string `json:"state"`
		Summary string `json:"summary"`
		At      string `json:"at"`
	} `json:"report,omitempty"`
}

// TicketGate is a question for the person that holds the ticket until
// answered (ADR 0016); the first answer counts.
type TicketGate struct {
	ID         string   `json:"id"`
	Question   string   `json:"question"`
	Options    []string `json:"options,omitempty"`
	AskedBy    string   `json:"askedBy"`
	Attempt    int      `json:"attempt,omitempty"`
	State      string   `json:"state"` // open | answered | withdrawn
	At         string   `json:"at"`
	Answer     string   `json:"answer,omitempty"`
	AnsweredBy string   `json:"answeredBy,omitempty"`
	AnsweredAt string   `json:"answeredAt,omitempty"`
}

// gateActionPrefix starts the id of a gate option's button:
// gate-<8 of the gate's id>-<index> of the option in the ticket's first open gate, which Alcove's button ids
// (lowercase letters, digits, _ and -, at most 32) allow; the host keeps
// that gate (openGates) to answer it.
const gateActionPrefix = "gate-"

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
	// Detail is markdown the panel shows under the row: the open questions
	// and the runs (ADR 0016).
	Detail   string          `json:"detail,omitempty"`
	Attempts []TicketAttempt `json:"attempts,omitempty"`
	Gates    []TicketGate    `json:"gates,omitempty"`
	// Issue is the organisation's Issue the Ticket is, if it is one.
	Issue *Issue `json:"issue,omitempty"`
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
	// Repos, on a member's bot that takes the organisation's code Issues
	// (kind "bot", id "bot:<id>"), are the repository patterns it takes:
	// the engine gives it the Issues of matching repositories and no others.
	Repos []string `json:"repos,omitempty"`
}

// terminal panel states; finished rows leave the panel after panelKeep.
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
	canContinue := false
	h.mu.Lock()
	// Different attempts can run in separate isolated workspaces. Never
	// open an arbitrary earlier attempt just because the ticket id matches.
	if n := len(t.Attempts); n > 0 {
		if task := h.st.Tasks[t.Attempts[n-1].ID]; task != nil && task.TicketID == t.ID {
			row.WorkspaceID = task.Workspace
			canContinue = task.State == "failed" && !task.Brief && task.Session != "" && task.Workspace != "" && h.cfg.PromptTask != nil
		}
	} else {
		for _, task := range h.st.Tasks {
			if task.TicketID == t.ID && task.Workspace != "" {
				row.WorkspaceID = task.Workspace
				break
			}
		}
	}
	h.mu.Unlock()
	// An organisation Issue a member's bot takes is that bot's row: Alcove
	// names the bot of executor bot:<id> where the row waits. Its title is
	// the Issue's own, the one the bot's card will have, also for a Ticket
	// the engine titled with the model's label before it kept the Issue's.
	_, owned := h.issueOwner(t.Executor, "")
	if t.Parent == "" {
		h.mu.Lock()
		if it := h.st.OrgItems[issueItemID(t.Trigger)]; it != nil {
			if owned && it.Issue != "" {
				row.Title = it.Issue
			}
			if it.IssueID != "" {
				row.Issue = &Issue{ID: it.IssueID, Title: it.Issue}
			}
		}
		h.mu.Unlock()
	}
	if t.State == "awaiting_start" && t.Parent == "" {
		row.Actions = []PanelAction{
			{ID: "start", Label: "开工", Style: "primary"},
			{ID: "return", Label: "退回", Style: "danger"},
		}
	}
	// The first open gate's options are buttons (at most 4, as the panel
	// takes); the first answer counts. Later gates show in the detail and
	// get their buttons once it is answered.
	h.mu.Lock()
	if h.openGates == nil {
		h.openGates = map[string]TicketGate{}
	}
	delete(h.openGates, t.ID)
	for _, g := range t.Gates {
		if g.State != "open" || len(row.Actions) > 0 {
			continue
		}
		h.openGates[t.ID] = g
		for i, o := range g.Options {
			if i == 4 {
				break
			}
			style := ""
			if i == 0 {
				style = "primary"
			}
			row.Actions = append(row.Actions, PanelAction{ID: gateAction(g.ID, i), Label: clipLabel(o, 20), Style: style})
		}
	}
	_, gated := h.openGates[t.ID]
	h.mu.Unlock()
	// Gates and workspace choices have their own handling. Offer a retry
	// only for the latest stalled assignment, never for a live turn.
	if t.Parent == "" && t.State == "waiting" && len(row.Actions) == 0 {
		if n := len(t.Attempts); n > 0 && !gated && t.Question == "" && (t.Assignment == nil || t.Assignment.State != "workspace") {
			last := t.Attempts[n-1]
			if last.ID != "" && last.Report != nil && (last.Report.State == "failed" || last.Report.State == "blocked") {
				label := "重试"
				if canContinue && stoppedTurn(last.Report.Summary) {
					label = "继续"
				}
				row.Actions = append(row.Actions, PanelAction{ID: retryButton(last.ID), Label: label, Style: "primary"})
			}
		}
		row.Actions = append(row.Actions, PanelAction{ID: "cancel", Label: "取消", Style: "danger"})
	}
	row.Attempts, row.Gates = t.Attempts, t.Gates
	row.Detail = panelDetail(t)
	// Children not yet terminal are editable (executor reassignment, cancel).
	if t.Parent != "" && !panelTerminal(t.State) {
		row.Editable = true
	}
	if len(t.Deliverable) > 0 && string(t.Deliverable) != "null" {
		row.Deliverable = panelDeliverable(t.Deliverable)
	}
	return row
}

// panelDetail is the row's markdown: the questions waiting for the person,
// then the runs when there was more than one. At most 16 KiB.
func panelDetail(t TicketChanged) string {
	var b strings.Builder
	if t.StartPlan != "" {
		fmt.Fprintf(&b, "**执行方案**\n\n%s\n\n", t.StartPlan)
	}
	if a := t.Assignment; a != nil && a.State == "workspace" {
		b.WriteString("**等你选文件夹**：选好才会开始。\n\n")
	}
	if n := len(t.Attempts); n > 0 && t.State == "waiting" {
		if r := t.Attempts[n-1].Report; r != nil && r.State == "failed" {
			fmt.Fprintf(&b, "**没有做成**：%s\n\n", r.Summary)
		}
	}
	for _, g := range t.Gates {
		switch g.State {
		case "open":
			fmt.Fprintf(&b, "**等你决定**：%s\n\n", g.Question)
		case "answered":
			fmt.Fprintf(&b, "已答：%s → %s（%s）\n\n", g.Question, g.Answer, g.AnsweredBy)
		}
	}
	if len(t.Attempts) > 1 {
		b.WriteString("执行记录：\n")
		for _, a := range t.Attempts {
			line := fmt.Sprintf("- 第 %d 次 · %s", a.Attempt, attemptState(a))
			if a.Executor != "" {
				line += " · " + a.Executor
			}
			if a.Report != nil && a.Report.Summary != "" {
				line += " · " + clipUTF8(a.Report.Summary, 120)
			}
			b.WriteString(line + "\n")
		}
	}
	return clipUTF8(strings.TrimSpace(b.String()), 16*1024)
}

// attemptState is how a run ended, or that it runs.
func attemptState(a TicketAttempt) string {
	switch {
	case a.State != "ended":
		return map[string]string{"pending": "排队", "running": "进行中"}[a.State]
	case a.EndedReason == "retried":
		return "已重试"
	case a.EndedReason == "reassigned":
		return "已改派"
	case a.EndedReason == "hostRestarted":
		return "宿主重启"
	case a.EndedReason == "cancelled":
		return "已取消"
	case a.EndedReason == "split":
		return "已拆分"
	}
	return "已结束"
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

// clipLabel cuts a button label to at most n characters.
func clipLabel(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}

// gateAction is the button id of option i of gate id: gate-<8 of its id>-<i>.
func gateAction(id string, i int) string {
	short := strings.ToLower(id)
	var b strings.Builder
	for _, r := range short {
		if b.Len() == 8 {
			break
		}
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	return gateActionPrefix + b.String() + "-" + strconv.Itoa(i)
}

// itoa0 is n in decimal, 0 included.
func itoa0(n int) string { return strconv.Itoa(n) }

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
// to the panel; a terminal row stays until the retention sweep takes it off
// (panelSweepLocked).
func (h *Host) ticketChanged(raw json.RawMessage) {
	var q struct {
		Ticket TicketChanged `json:"ticket"`
	}
	if json.Unmarshal(raw, &q) != nil || q.Ticket.ID == "" {
		return
	}
	h.mu.Lock()
	card := h.cardChangedLocked(q.Ticket)
	h.mu.Unlock()
	if !card && q.Ticket.Parent == "" && q.Ticket.StartPlan != "" && h.cfg.OrgListener != nil {
		h.issuePlan(q.Ticket)
	}
	if card {
		return
	}
	// An Index Ticket accepted directly for an executor is adopted as a board
	// card (cards.adopt); a host without cards.adopt falls back to the panel.
	if h.adoptTicket(q.Ticket) {
		return
	}
	h.pushPanelTicket(q.Ticket)
}

// pushPanelTicket pushes one ticket.changed onto Alcove's task panel.
func (h *Host) pushPanelTicket(t TicketChanged) {
	if h.cfg.UpsertPanelTask == nil {
		return
	}
	h.mu.Lock()
	if h.panelTickets == nil {
		h.panelTickets = make(map[string]string)
	}
	h.panelTickets[t.ID] = t.Parent
	h.mu.Unlock()
	row := h.panelOf(t)
	h.panelOp.Lock()
	defer h.panelOp.Unlock()
	h.mu.Lock()
	push := h.recordPanelRowLocked(row, h.cfg.Now())
	h.mu.Unlock()
	ctx, cancel := context.WithTimeout(h.ctx, 15*time.Second)
	defer cancel()
	for _, r := range push {
		if err := h.cfg.UpsertPanelTask(ctx, r); err != nil {
			// A row restored for a live child stays marked deleted, so the
			// child's next change tries it again; the rest would be refused
			// without it.
			h.logf("warn", "panel upsert %s: %v", r.ID, err)
			return
		}
		h.mu.Lock()
		if rec := h.panelRows[r.ID]; rec != nil {
			rec.deleted = time.Time{}
		}
		h.mu.Unlock()
	}
}

// Panel button ids are limited to 32 characters. Bind a retry to the
// attempt shown, then send the complete id for the engine to check again.
func retryButton(id string) string {
	return fmt.Sprintf("retry-%.12x", sha256.Sum256([]byte(id)))
}

func (h *Host) retryChange(id, action string) (map[string]any, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	rec := h.panelRows[id]
	if rec == nil || rec.row.State != "waiting" || len(rec.row.Attempts) == 0 {
		return nil, false
	}
	last := rec.row.Attempts[len(rec.row.Attempts)-1]
	for _, button := range rec.row.Actions {
		if button.ID == action && action == retryButton(last.ID) {
			// A stopped turn recorded by an older sidecar predates the
			// Interrupted flag for user stops. Its original session survives.
			if last.Report != nil && stoppedTurn(last.Report.Summary) && rec.row.WorkspaceID != "" && h.cfg.PromptTask != nil {
				old := h.st.Tasks[last.ID]
				if old == nil || old.TicketID != id || old.State != "failed" || old.Workspace != rec.row.WorkspaceID {
					return nil, false
				}
				old.Interrupted = !old.Brief && old.Session != ""
			}
			return map[string]any{"kind": "retry", "assignmentId": last.ID}, true
		}
	}
	return nil, false
}

// PanelEdit forwards a panel edit to the engine as plan.update; the answer
// is the panel's accepted/reason. Actions from the row's buttons map to
// their change kinds.
func (h *Host) PanelEdit(id string, change map[string]any) (bool, string) {
	// The engine exits when idle; a button pressed later (开工 on a plan
	// that waited) starts it again rather than being refused.
	s := h.attachedEngine(engineWait)
	if s == nil {
		return false, "the engine is not attached"
	}
	// A gate option's button answers the gate (ADR 0016).
	if action, ok := change["action"].(string); ok && strings.HasPrefix(action, gateActionPrefix) {
		return h.answerGate(s, id, action, change)
	}
	// Button actions map to plan.update change kinds.
	if action, ok := change["action"].(string); ok {
		if strings.HasPrefix(action, "retry-") {
			change, ok = h.retryChange(id, action)
			if !ok {
				return false, "任务状态已改变，请刷新后再试"
			}
		} else {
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
		case change["review"] != nil:
			// Comments on the task's diff (ADR 0018 决定 4).
			change = map[string]any{"kind": "review", "text": change["review"]}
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
	// The plan card of an organisation Issue asks for the same start: a
	// click on either answers both. ticket.changed covers this too; this
	// holds when that notification is lost.
	if kind := change["kind"]; out.Applied && (kind == "start" || kind == "return") {
		h.settleIssuePlan(id, kind == "return")
	}
	return out.Applied, out.Reason
}

// dropDeclined ends the ticket of a run the person declined, by the engine's
// plan.update cancel as the row's 取消 does.
func (h *Host) dropDeclined(ticket string) {
	if ticket == "" {
		return
	}
	if ok, why := h.PanelEdit(ticket, map[string]any{"kind": "cancel"}); !ok {
		h.logf("warn", "ending the declined ticket %s: %s", ticket, why)
	}
}

// answerGate forwards a gate option's button as gate.answer; a conflict
// says who answered first.
func (h *Host) answerGate(s *session, ticketID, action string, change map[string]any) (bool, string) {
	h.mu.Lock()
	g, ok := h.openGates[ticketID]
	h.mu.Unlock()
	// The button names the question it answers: a late click on a question
	// answered since does not answer the next one.
	i := -1
	for k := range g.Options {
		if ok && action == gateAction(g.ID, k) {
			i = k
		}
	}
	if !ok || i < 0 {
		return false, "the question was answered or withdrawn"
	}
	gateID, option := g.ID, g.Options[i]
	by, _ := change["by"].(string)
	if by == "" {
		by = "本机"
	}
	ctx, cancel := context.WithTimeout(h.ctx, 20*time.Second)
	defer cancel()
	var out struct {
		Accepted bool   `json:"accepted"`
		Reason   string `json:"reason,omitempty"`
		Conflict *struct {
			Answer string `json:"answer"`
			By     string `json:"by"`
			At     string `json:"at"`
		} `json:"conflict,omitempty"`
	}
	if err := s.conn.Call(ctx, "gate.answer", map[string]any{"ticketId": ticketID, "gateId": gateID, "answer": option, "by": by}, &out); err != nil {
		return false, err.Error()
	}
	if out.Conflict != nil {
		return false, fmt.Sprintf("已被%s在 %s 答复：%s", out.Conflict.By, out.Conflict.At, out.Conflict.Answer)
	}
	return out.Accepted, out.Reason
}

// panelKeep is how long a finished row stays on the panel: as long as tidy
// changes stay listed (tidyKeep), the panel's own 7 days.
const panelKeep = tidyKeep

// panelRow is a row pushed to the panel. A finished row is deleted
// logically: once panelKeep has passed the sweep takes it off Alcove's panel,
// where it would count toward the plugin's row limit, and keeps it here
// marked deleted. Its ticket is untouched in the engine.
type panelRow struct {
	row      PanelTask
	finished time.Time // when the row turned terminal; zero while live
	deleted  time.Time // when the sweep took it off the panel; zero while shown
}

// recordPanelRowLocked records a ticket's new row and returns the rows to
// push, parents first. A deleted row that is still terminal stays off the
// panel, and so does a new terminal row under a deleted parent; a row that
// is live again comes back, with any deleted parent it needs.
func (h *Host) recordPanelRowLocked(row PanelTask, now time.Time) []PanelTask {
	if h.panelRows == nil {
		h.panelRows = make(map[string]*panelRow)
	}
	rec := h.panelRows[row.ID]
	if rec == nil {
		rec = &panelRow{}
		h.panelRows[row.ID] = rec
	}
	rec.row = row
	if panelTerminal(row.State) {
		if rec.finished.IsZero() {
			rec.finished = now
		}
		if rec.deleted.IsZero() && h.panelDeletedLocked(row.ParentID) {
			rec.deleted = now
		}
		if !rec.deleted.IsZero() {
			return nil
		}
		return []PanelTask{row}
	}
	// The deleted marks of the row and of the parents it brings back are
	// cleared only once their push succeeds (ticketChanged): one refused,
	// say by the panel's row limit, is tried again on the next change.
	rec.finished = time.Time{}
	var push []PanelTask
	seen := map[string]bool{row.ID: true}
	for id := row.ParentID; id != "" && !seen[id]; {
		seen[id] = true
		p := h.panelRows[id]
		if p == nil || p.deleted.IsZero() {
			break
		}
		push = append([]PanelTask{p.row}, push...)
		id = p.row.ParentID
	}
	return append(push, row)
}

// panelDeletedLocked reports whether the row id was swept off the panel.
func (h *Host) panelDeletedLocked(id string) bool {
	if id == "" {
		return false
	}
	p := h.panelRows[id]
	return p != nil && !p.deleted.IsZero()
}

// panelSweepLocked starts taking off the panel the rows finished more than
// panelKeep ago, and returns how long until the next one is due. Alcove
// removes a row's children with it, so a row goes only once every child
// still shown is due too.
func (h *Host) panelSweepLocked(now time.Time) time.Duration {
	if h.cfg.RemovePanelTask == nil || h.sweeping {
		return maxWait
	}
	wait := maxWait
	ready := map[string]bool{}
	for id, rec := range h.panelRows {
		if rec.finished.IsZero() || !rec.deleted.IsZero() {
			continue
		}
		if d := rec.finished.Add(panelKeep).Sub(now); d > 0 {
			wait = min(wait, d)
			continue
		}
		if !h.panelHeldLocked(id, now, map[string]bool{}) {
			ready[id] = true
		}
	}
	var due []string
	for id := range ready {
		if !h.panelAncestorInLocked(id, ready) {
			due = append(due, id) // the others go with it
		}
	}
	if len(due) > 0 {
		h.sweeping = true
		go h.panelSweep(due)
	}
	return wait
}

// panelAncestorInLocked reports whether a parent of id, or a parent of
// that, is in set.
func (h *Host) panelAncestorInLocked(id string, set map[string]bool) bool {
	seen := map[string]bool{id: true}
	for rec := h.panelRows[id]; rec != nil; {
		pid := rec.row.ParentID
		if pid == "" || seen[pid] {
			return false
		}
		if set[pid] {
			return true
		}
		seen[pid] = true
		rec = h.panelRows[pid]
	}
	return false
}

// panelHeldLocked reports whether a shown child of id, or of its children,
// is live or not due yet.
func (h *Host) panelHeldLocked(id string, now time.Time, seen map[string]bool) bool {
	if seen[id] {
		return false
	}
	seen[id] = true
	for cid, c := range h.panelRows {
		if c.row.ParentID != id || !c.deleted.IsZero() {
			continue
		}
		if c.finished.IsZero() || now.Before(c.finished.Add(panelKeep)) || h.panelHeldLocked(cid, now, seen) {
			return true
		}
	}
	return false
}

// panelSweep takes the rows off Alcove's panel and marks them, and the
// children Alcove removed with them, deleted. It holds panelOp for each
// row, so no push lands between the check and the remove: a row, or a
// shown child of it, that turned live or finished again since the sweep
// chose it stays, and is left to a later sweep.
func (h *Host) panelSweep(ids []string) {
	defer func() {
		h.mu.Lock()
		h.sweeping = false
		h.mu.Unlock()
	}()
	for _, id := range ids {
		h.panelSweepOne(id)
	}
}

func (h *Host) panelSweepOne(id string) {
	h.panelOp.Lock()
	defer h.panelOp.Unlock()
	h.mu.Lock()
	now := h.cfg.Now()
	due := true
	for _, r := range h.panelSubtreeLocked(id) {
		if rec := h.panelRows[r.ID]; rec == nil || !rec.deleted.IsZero() ||
			rec.finished.IsZero() || now.Before(rec.finished.Add(panelKeep)) {
			due = false
		}
	}
	h.mu.Unlock()
	if !due {
		return
	}
	ctx, cancel := context.WithTimeout(h.ctx, 15*time.Second)
	err := h.cfg.RemovePanelTask(ctx, id)
	cancel()
	if err != nil {
		h.logf("warn", "panel remove %s: %v", id, err)
		return
	}
	h.mu.Lock()
	h.markPanelDeletedLocked(id, h.cfg.Now(), map[string]bool{})
	h.mu.Unlock()
}

// panelSubtreeLocked is id's row and the shown rows under it, parents first.
func (h *Host) panelSubtreeLocked(id string) []PanelTask {
	var out []PanelTask
	seen := map[string]bool{}
	queue := []string{id}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		if seen[cur] {
			continue
		}
		seen[cur] = true
		rec := h.panelRows[cur]
		if rec == nil || (cur != id && !rec.deleted.IsZero()) {
			continue
		}
		out = append(out, rec.row)
		for cid, c := range h.panelRows {
			if c.row.ParentID == cur {
				queue = append(queue, cid)
			}
		}
	}
	return out
}

func (h *Host) markPanelDeletedLocked(id string, now time.Time, seen map[string]bool) {
	if seen[id] {
		return
	}
	seen[id] = true
	if rec := h.panelRows[id]; rec != nil && rec.deleted.IsZero() {
		rec.deleted = now
	}
	for cid, c := range h.panelRows {
		if c.row.ParentID == id {
			h.markPanelDeletedLocked(cid, now, seen)
		}
	}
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

// engineWait bounds how long a panel edit waits for the engine to start.
const engineWait = 20 * time.Second

// attachedEngine is the attached engine, started and waited for up to wait
// when there is none; nil when it did not attach in time.
func (h *Host) attachedEngine(wait time.Duration) *session {
	h.mu.Lock()
	if s := h.engine; s != nil && s.attached && !s.closing {
		h.mu.Unlock()
		return s
	}
	h.wanted++
	h.mu.Unlock()
	defer func() {
		h.mu.Lock()
		h.wanted--
		h.mu.Unlock()
	}()
	h.poke()
	deadline := time.Now().Add(wait)
	for time.Now().Before(deadline) {
		select {
		case <-h.ctx.Done():
			return nil
		case <-time.After(100 * time.Millisecond):
		}
		h.mu.Lock()
		s := h.engine
		h.mu.Unlock()
		if s != nil && s.attached && !s.closing {
			return s
		}
	}
	return nil
}

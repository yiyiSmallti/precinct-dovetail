package core

// Local tasks from the org bot (Cloister API 1.3.0, architecture "云端 bot
// 发起的本地任务"): the cloud bot's engine asks the user's devices to run a
// ticket's work locally. Every device shows a confirmation card; the user
// picks one of this device's org workspaces (or declines). The first answer
// of any device wins. The accepted task runs as this plugin's own session
// in that workspace (Alcove session.prompt): on the org gateway route, with
// approvals and questions shown on the workspace like any other. When the
// session is idle its last answer goes back as the worker's final report;
// follow-ups (input) are prompted into the same session, stop cancels it.
// Worker events are queued in the state file and posted until Cloister has
// them (it relays them to the engine as task.update).
//
// In the cloud instead (API 1.7.0): the card also offers each org workspace
// this device holds. The device dispatches the work there as a cloud task
// for the launch's Ticket (the workspace's own dispatch: push, hand the
// lease to the task, read-only here), then answers with the task's id.
// Cloister relays the task's events to the engine itself; the task's own
// card (tasks.go) has its controls, and its result comes back into the
// folder when the lease does.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	alcove "github.com/yiyiSmallti/precinct-dovetail/sdk/alcove-plugin-go"

	"github.com/yiyiSmallti/precinct-dovetail/plugins/alcove/cloister/internal/cloister"
)

// localCardPrefix starts a local task card's inbox item id.
const localCardPrefix = "local-task:"

// LocalTask is one local task request, as this device knows it.
type LocalTask struct {
	ID        string    `json:"id"`
	Title     string    `json:"title"`
	TicketID  string    `json:"ticket_id,omitempty"`
	Prompt    string    `json:"prompt"`
	ExpiresAt string    `json:"expires_at,omitempty"`
	At        time.Time `json:"at"`
	// State: offered (card shown) | answering | running | cloud (runs as
	// CloudTask) | done | closed (answered elsewhere, declined, expired or
	// withdrawn).
	State string `json:"state"`
	// CloudTask is the cloud task dispatched for it from this device, kept
	// from the dispatch on so a lost answer is retried with the same task
	// and an acceptance settled while the sidecar was down is not run here.
	CloudTask string `json:"cloud_task,omitempty"`
	// Note is the card's last line for done/closed tasks.
	Note string `json:"note,omitempty"`
	// Workspace is the Alcove workspace the task runs in (accepted here);
	// while answering it is the one the user picked, kept so an acceptance
	// whose answer response was lost can still start (AcceptedHere).
	Workspace string `json:"workspace,omitempty"`
	// AcceptedHere: Cloister settled the request as accepted by this device.
	AcceptedHere bool `json:"accepted_here,omitempty"`
	// Turns counts the session's idle reports, for event ids.
	Turns int `json:"turns,omitempty"`
	// Stopped: the engine stopped it; a late idle is not reported.
	Stopped bool `json:"stopped,omitempty"`
	// Interrupted: it was running here when Alcove or the plugin restarted.
	// It is offered again (already accepted here) until the user starts it
	// once more or stops it; Halted is set once the old session was
	// cancelled, Interrupts numbers the reports telling the bot.
	Interrupted bool `json:"interrupted,omitempty"`
	Halted      bool `json:"halted,omitempty"`
	Interrupts  int  `json:"interrupts,omitempty"`
	// Run counts the runs started again after an interruption; each has a
	// session of its own, so a late idle of an earlier one is not taken
	// for this run's answer.
	Run int `json:"run,omitempty"`
	// cardTitle is the title showLocalTask gave the card last, for the
	// panel row.
	cardTitle string
	// Outbox holds worker events Cloister has not taken yet, in order.
	Outbox []map[string]any `json:"outbox,omitempty"`
}

// keepLocalTasks bounds how many finished requests the state keeps (they
// guard against a replayed launch).
const keepLocalTasks = 50

func sessionOf(taskID string) string { return "task-" + taskID }

// session is the worker session of the task's current run.
func (t *LocalTask) session() string {
	if t.Run == 0 {
		return sessionOf(t.ID)
	}
	return fmt.Sprintf("%s@%d", sessionOf(t.ID), t.Run)
}

// localTask handles one local_task event.
func (c *Core) localTask(ctx context.Context, e *cloister.LocalTask) {
	if e.TaskID == "" {
		return
	}
	c.mu.Lock()
	if c.st.LocalTasks == nil {
		c.st.LocalTasks = map[string]*LocalTask{}
	}
	t := c.st.LocalTasks[e.TaskID]
	me := c.st.DeviceID
	var cancel, prompt, session string
	var pruned []string
	start := false
	switch e.Op {
	case "launch":
		if t != nil {
			c.mu.Unlock()
			return // replayed
		}
		t = &LocalTask{ID: e.TaskID, Title: e.Title, TicketID: e.TicketID, Prompt: e.Prompt, ExpiresAt: e.ExpiresAt, At: time.Now(), State: "offered"}
		c.st.LocalTasks[e.TaskID] = t
		pruned = pruneLocalTasks(c.st.LocalTasks)
	case "settled":
		if t == nil || t.Interrupted || (t.State != "offered" && t.State != "answering") {
			break
		}
		switch {
		case e.State == "accepted" && e.DeviceID == me:
			// Our own answer echoed back; the answer call moves it on,
			// unless it already gave up (lost response, restart).
			t.AcceptedHere = true
			start = t.State == "offered" && t.Workspace != ""
		case e.State == "accepted":
			t.State, t.Note = "closed", "已由你的另一台设备接下。"
		case e.State == "declined":
			t.State, t.Note = "closed", "已拒绝。"
		default:
			t.State, t.Note = "closed", "没有在时限内确认，已作废。"
		}
	case "input":
		if t != nil && t.State == "running" && e.Text != "" {
			prompt = e.Text
		}
	case "stop":
		if t == nil {
			break
		}
		why := "日常助手撤回了这个任务。"
		if e.Reason != "" {
			why = "日常助手撤回了这个任务：" + e.Reason
		}
		switch t.State {
		case "offered", "answering":
			if t.Interrupted && !t.Halted {
				cancel = t.Workspace // the session from before the restart
			}
			t.State, t.Note, t.Interrupted = "closed", why, false
		case "running":
			t.State, t.Note, t.Stopped = "done", why, true
			cancel = t.Workspace
			t.Outbox = append(t.Outbox, map[string]any{"id": t.ID + ":ended", "kind": "ended", "reason": orDefault(e.Reason, "stopped by the bot")})
		}
	}
	ws, orphan := "", false
	if t != nil {
		ws, session = t.Workspace, t.session()
		// Settled for someone else, expired or withdrawn: a cloud task
		// dispatched for it was never linked and would run for nobody.
		if t.State == "closed" && t.CloudTask != "" {
			c.unlinkLocked(t)
			orphan = true
		}
	}
	c.save()
	c.mu.Unlock()
	c.dropLocalCards(ctx, pruned)
	if t == nil {
		return
	}
	if orphan {
		c.cancelUnlinked(ctx)
	}
	if start {
		c.startLocalTask(ctx, t.ID)
		return
	}
	if cancel != "" {
		if _, err := c.h.SessionCancel(ctx, cancel, session); err != nil {
			c.logf("warn", "local task %s: cancel: %v", t.ID, err)
		}
		c.spawn(func() { c.flushLocalUpdates(context.Background()) })
	}
	if prompt != "" {
		if _, err := c.h.SessionPrompt(ctx, ws, session, "（来自日常助手的追问）\n\n"+prompt); err != nil {
			// A dropped requirement must not end in a success report: the
			// task fails and the bot decides what to do next.
			c.logf("warn", "local task %s: follow-up: %v", t.ID, err)
			c.mu.Lock()
			t.Stopped = true
			c.mu.Unlock()
			if _, err := c.h.SessionCancel(ctx, ws, session); err != nil {
				c.logf("warn", "local task %s: cancel: %v", t.ID, err)
			}
			c.finishLocalTask(t.ID, map[string]any{"kind": "failed", "reason": "追问没能送达本机会话：" + err.Error()}, "追问没能送达本机会话，任务已结束："+err.Error())
		}
	}
	c.showLocalTask(ctx, e.TaskID)
}

func orDefault(s, d string) string {
	if s == "" {
		return d
	}
	return s
}

// pruneLocalTasks drops the oldest finished requests beyond keepLocalTasks
// and returns their ids (their cards must go too: a later wipe only knows
// the tasks still in the state).
func pruneLocalTasks(m map[string]*LocalTask) (gone []string) {
	if len(m) <= keepLocalTasks {
		return nil
	}
	var old []*LocalTask
	for _, t := range m {
		if (t.State == "done" || t.State == "closed" || t.State == "cloud") && len(t.Outbox) == 0 {
			old = append(old, t)
		}
	}
	sort.Slice(old, func(i, j int) bool { return old[i].At.Before(old[j].At) })
	for _, t := range old {
		if len(m) <= keepLocalTasks {
			return
		}
		delete(m, t.ID)
		gone = append(gone, t.ID)
	}
	return
}

// dropLocalCards replaces pruned tasks' cards with a stub without org
// content.
func (c *Core) dropLocalCards(ctx context.Context, ids []string) {
	for _, id := range ids {
		if c.cfg.Panel {
			if err := c.h.RemoveTask(ctx, localPanelID(id)); err != nil {
				c.logf("warn", "local task panel row %s: remove: %v", id, err)
			}
			continue
		}
		c.post(alcove.InboxItem{ID: localCardPrefix + id, Kind: "message", Text: "（较早的本机任务请求，已清理）"})
	}
}

// refreshLocalCards re-posts the cards still waiting for an answer, after
// this device's org workspaces changed (their run buttons follow them), and
// starts tasks Cloister settled as accepted here while the sidecar was down.
func (c *Core) refreshLocalCards(ctx context.Context) {
	c.mu.Lock()
	var ids, start []string
	halt := map[string]string{}
	for id, t := range c.st.LocalTasks {
		switch {
		case t.State == "offered" && t.Interrupted:
			// Interrupted by a restart: it waits for the user. If only the
			// plugin restarted, its old session may still be working.
			if !t.Halted {
				halt[id] = t.Workspace + "\x00" + t.session()
			}
			ids = append(ids, id)
		case t.State == "offered" && t.AcceptedHere && t.Workspace != "":
			// Accepted here before a restart cut the answer short.
			start = append(start, id)
		case t.State == "offered":
			ids = append(ids, id)
		}
	}
	c.mu.Unlock()
	for id, old := range halt {
		ws, session, _ := strings.Cut(old, "\x00")
		if _, err := c.h.SessionCancel(ctx, ws, session); err != nil {
			c.logf("warn", "local task %s: cancelling the interrupted session: %v", id, err)
			continue
		}
		c.mu.Lock()
		if t := c.st.LocalTasks[id]; t != nil && t.Interrupted {
			t.Halted = true
			c.save()
		}
		c.mu.Unlock()
	}
	for _, id := range start {
		c.startLocalTask(ctx, id)
	}
	for _, id := range ids {
		c.showLocalTask(ctx, id)
	}
}

// localWorkspaces are this device's org workspaces a task can run in: the
// ones Alcove still lists (each is attached to this plugin when marked).
func (c *Core) localWorkspaces() []*OrgWS {
	var out []*OrgWS
	for id, w := range c.st.Workspaces {
		if _, ok := c.known[id]; ok && !w.Removed {
			out = append(out, w)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// briefOf is the task's description for the card: the engine's prompt is
// JSON (ticket_id, title, assignment, trigger, batch, mandate).
func briefOf(prompt string) string {
	var p struct {
		Assignment string `json:"assignment"`
		Trigger    string `json:"trigger"`
		Mandate    string `json:"mandate"`
	}
	if json.Unmarshal([]byte(prompt), &p) != nil {
		return clip(prompt, 600)
	}
	var b strings.Builder
	if p.Assignment != "" {
		b.WriteString(clip(p.Assignment, 600))
	}
	if p.Trigger != "" {
		if b.Len() > 0 {
			b.WriteString("\n\n")
		}
		b.WriteString("起因：" + clip(p.Trigger, 300))
	}
	if p.Mandate != "" {
		b.WriteString("\n\n限制：" + clip(p.Mandate, 300))
	}
	return b.String()
}

func clip(s string, n int) string {
	r := []rune(strings.TrimSpace(s))
	if len(r) <= n {
		return string(r)
	}
	return string(r[:n]) + "…"
}

// showLocalTask posts or updates a task's card.
func (c *Core) showLocalTask(ctx context.Context, id string) {
	c.mu.Lock()
	t := c.st.LocalTasks[id]
	if t == nil {
		c.mu.Unlock()
		return
	}
	body := briefOf(t.Prompt)
	actions := []alcove.CardAction{}
	wsName := t.Workspace
	wsAlcove := ""
	if w := c.st.Workspaces[t.Workspace]; w != nil {
		wsName = w.Name
		wsAlcove = w.AlcoveID
	}
	title := "日常助手派来的任务："
	switch t.State {
	case "offered", "answering":
		list := c.localWorkspaces()
		switch {
		case t.Interrupted:
			// Accepted here already: only running it here again, or ending
			// it, settles it.
			title = "日常助手想在本机运行："
			body += "\n\nAlcove 重启时任务中断了，点运行可以重新开始；不想做了就点停止。"
			if len(list) == 0 {
				body += "\n\n这台设备上现在没有组织工作区，没法重新运行。可以到「设置 → 组织 → 组织工作区」里把一个文件夹设为组织工作区。"
			}
			for _, w := range list {
				actions = append(actions, alcove.CardAction{ID: "run:" + w.AlcoveID, Label: "在「" + w.Name + "」里重新运行", Style: "primary"})
			}
			actions = append(actions, alcove.CardAction{ID: "stop", Label: "停止", Style: "danger"})
		case t.CloudTask != "":
			// A cloud task was dispatched for it and the answer is not known
			// to have taken (lost, or the sidecar stopped): only answering
			// again with that task settles it. The task holds the lease now.
			title = "日常助手派来一个任务："
			body += fmt.Sprintf("\n\n已经在组织工作区「%s」上派出云端任务，还没确认交给日常助手。请重试确认。", wsName)
			actions = append(actions, alcove.CardAction{ID: "cloud:" + t.Workspace, Label: "重试派到云端（「" + wsName + "」）", Style: "primary"})
		default:
			if len(list) == 0 {
				title = "日常助手想在本机运行："
				body += "\n\n" + c.noWorkspaceNote()
			}
			for _, w := range list {
				actions = append(actions, alcove.CardAction{ID: "run:" + w.AlcoveID, Label: "在「" + w.Name + "」里运行", Style: "primary"})
			}
			// The cloud needs the Ticket (Cloister 1.7.0) and the workspace's
			// lease: a workspace held elsewhere cannot be handed to a task.
			cloud := false
			var held []string
			for _, w := range list {
				switch {
				case t.TicketID == "":
				case w.holding():
					cloud = true
					actions = append(actions, alcove.CardAction{ID: "cloud:" + w.AlcoveID, Label: "派到云端（「" + w.Name + "」）"})
				default:
					held = append(held, "「"+w.Name+"」")
				}
			}
			if len(list) > 0 {
				title = "日常助手想在本机运行："
				body += "\n\n选一个组织工作区在本机运行"
				if cloud {
					title = "日常助手派来一个任务："
					body += "，或者把它派到云端在那个组织工作区上运行"
				}
				body += "；也可以拒绝。"
				if t.ExpiresAt != "" {
					if at, err := time.Parse(time.RFC3339, t.ExpiresAt); err == nil {
						body += fmt.Sprintf("请在 %s 前确认。", at.Local().Format("15:04"))
					}
				}
			}
			switch {
			case len(held) == 1 && len(list) == 1:
				body += "\n\n这个组织工作区的写入权现在在别处，不能派到云端。"
			case len(held) > 0:
				body += "\n\n" + strings.Join(held, "") + "的写入权现在在别处，不能派到云端。"
			}
			actions = append(actions, alcove.CardAction{ID: "decline", Label: "拒绝", Style: "danger"})
		}
		if t.State == "answering" {
			actions = []alcove.CardAction{}
			body += "\n\n正在确认…"
		}
	case "running":
		title = "日常助手派来的本机任务："
		body += fmt.Sprintf("\n\n正在组织工作区「%s」里运行，进展在这个工作区里看，需要批准的操作也会在那里问你。", wsName)
		actions = append(actions, alcove.CardAction{ID: "stop", Label: "停止", Style: "danger"})
	case "cloud":
		body += fmt.Sprintf("\n\n已派到云端，在组织工作区「%s」上运行；这台设备上的这个工作区暂时只读。暂停、继续和批准在这个对话里它的云端任务卡片上，日常助手也会把进展告诉你。", wsName)
	default:
		body += "\n\n" + t.Note
	}
	card := &alcove.Card{Title: title + t.Title, Body: body, Actions: actions}
	t.cardTitle = card.Title
	tsnap := *t
	c.mu.Unlock()
	if c.cfg.Panel {
		c.upsertLocalPanel(ctx, &tsnap, body, actions, wsAlcove)
		return
	}
	if err := c.post(alcove.InboxItem{ID: localCardPrefix + id, Kind: "card", Card: card}); err != nil {
		c.logf("warn", "local task card %s: %v", id, err)
	}
}

// noWorkspaceNote is what a card says when this device has no org
// workspace to run the task in (c.mu held). Org backup folders only back
// up: they cannot take a task, and the card says so when that is all the
// device has.
func (c *Core) noWorkspaceNote() string {
	var backups []string
	for id, w := range c.st.Backups {
		if _, ok := c.known[id]; ok {
			backups = append(backups, "「"+w.Name+"」")
		}
	}
	sort.Strings(backups)
	if len(backups) == 0 {
		return "这台设备上还没有组织工作区，没法在这里运行。可以到「设置 → 组织 → 组织工作区」里把一个文件夹设为组织工作区，或者拒绝，让日常助手改派到云端。"
	}
	return "这台设备上只有组织备份文件夹（" + strings.Join(backups, "") + "），组织备份文件夹只做备份，不能接任务。要在这台设备上运行，请到「设置 → 组织 → 组织工作区」里把一个文件夹设为组织工作区；也可以拒绝，让日常助手改派到云端。"
}

// localPanelID is the local task's panel row id; the prefix keeps it out of
// the ticket namespaces the daily sidecar uses.
func localPanelID(id string) string { return localCardPrefix + id }

// upsertLocalPanel pushes the offer as a row of the task panel (ADR 0008:
// the panel is where members confirm work). The buttons are the card's,
// with the same action ids — OnTaskEdit forwards them to localTaskAction.
func (c *Core) upsertLocalPanel(ctx context.Context, t *LocalTask, body string, actions []alcove.CardAction, wsAlcove string) {
	title := t.cardTitle
	if title == "" {
		title = "日常助手派来的任务：" + t.Title
	}
	state := map[string]string{
		"offered": "awaiting_start", "answering": "awaiting_start",
		"running": "running", "cloud": "running",
		"done": "done", "closed": "cancelled",
	}[t.State]
	if state == "" {
		state = "awaiting_start"
	}
	row := alcove.PanelTask{
		ID:     localPanelID(t.ID),
		Title:  title,
		State:  state,
		Origin: "cloister",
		Detail: body,
	}
	if t.State == "running" || t.State == "cloud" {
		row.WorkspaceID = wsAlcove
	}
	for _, a := range actions {
		row.Actions = append(row.Actions, alcove.PanelAction{ID: panelActionID(a.ID), Label: a.Label, Style: a.Style})
	}
	if err := c.h.UpsertTask(ctx, row); err != nil {
		c.logf("warn", "local task panel row %s: %v", t.ID, err)
	}
}

// Panel button ids are [a-z0-9_-] only: the card's "run:<ws>" and
// "cloud:<ws>" travel on the panel as "run_<ws>" and "cloud_<ws>".
func panelActionID(card string) string {
	for _, p := range []string{"run", "cloud"} {
		if ws, ok := strings.CutPrefix(card, p+":"); ok {
			return p + "_" + ws
		}
	}
	return card
}

func cardActionID(panel string) string {
	for _, p := range []string{"run", "cloud"} {
		if ws, ok := strings.CutPrefix(panel, p+"_"); ok {
			return p + ":" + ws
		}
	}
	return panel
}

// PanelTaskEdit is the host's onTaskEdit for this plugin's rows
// (task_source). Buttons carry the local task card's action ids.
func (c *Core) PanelTaskEdit(id string, change map[string]any) (bool, string) {
	action, _ := change["action"].(string)
	if task, ok := strings.CutPrefix(id, deliverPrefix); ok && action != "" {
		return c.deliverAction(task, action)
	}
	if action == "" || !strings.HasPrefix(id, localCardPrefix) {
		return false, "unknown panel row"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := c.localTaskAction(ctx, strings.TrimPrefix(id, localCardPrefix), cardActionID(action)); err != nil {
		return false, err.Error()
	}
	return true, ""
}

// localTaskAction handles a local task card's button.
func (c *Core) localTaskAction(ctx context.Context, id, action string) error {
	c.mu.Lock()
	t := c.st.LocalTasks[id]
	if t == nil {
		c.mu.Unlock()
		return fmt.Errorf("没有本机任务 %s", id)
	}
	state, interrupted := t.State, t.Interrupted
	c.mu.Unlock()
	switch {
	case action == "stop":
		if state != "running" && !(state == "offered" && interrupted) {
			return errors.New("任务已经不在运行")
		}
		return c.stopLocalTask(ctx, id)
	case action == "decline", strings.HasPrefix(action, "run:"):
		if state != "offered" {
			return errors.New("这个请求已经处理过了")
		}
		if interrupted {
			ws, ok := strings.CutPrefix(action, "run:")
			if !ok {
				return errors.New("这个任务已经由这台设备接下，不想做了请点停止")
			}
			return c.restartLocalTask(ctx, id, ws)
		}
	case strings.HasPrefix(action, "cloud:"):
		if state != "offered" || interrupted {
			return errors.New("这个请求已经处理过了")
		}
		return c.localTaskToCloud(ctx, id, strings.TrimPrefix(action, "cloud:"))
	default:
		return fmt.Errorf("未知的操作 %s", action)
	}
	ws, accept := strings.CutPrefix(action, "run:")
	// With a cloud task dispatched for it, Cloister may already have taken
	// that answer: only the same answer again can tell.
	c.mu.Lock()
	pending := t.CloudTask != ""
	c.mu.Unlock()
	if pending {
		return errors.New("已经为它派出云端任务，请在卡片上重试派到云端")
	}
	if accept {
		c.mu.Lock()
		ok := false
		for _, w := range c.localWorkspaces() {
			if w.AlcoveID == ws {
				ok = true
			}
		}
		c.mu.Unlock()
		if !ok {
			return errors.New("这个文件夹已经不是组织工作区了")
		}
	}
	c.mu.Lock()
	t.State, t.Note, t.Workspace = "answering", "", ws
	c.save()
	c.mu.Unlock()
	c.showLocalTask(ctx, id)
	err := c.call(ctx, func(tok string) error {
		reason := ""
		if !accept {
			reason = "用户在设备上拒绝了"
		}
		return c.client().LocalTaskAnswer(ctx, tok, id, accept, ws, "", reason)
	})
	c.mu.Lock()
	// Cloister already settled it as ours (the response was lost, or a
	// retry got 409): it is accepted all the same.
	ours := accept && t.AcceptedHere
	c.mu.Unlock()
	switch {
	case ours || (accept && err == nil):
		c.startLocalTask(ctx, id)
		return nil
	case cloister.Status(err) == 409:
		c.setLocalStateIf(id, "answering", "closed", "这个请求已经由别的设备处理，或者已经过期。")
		c.showLocalTask(ctx, id)
		return nil
	case err != nil:
		c.setLocalStateIf(id, "answering", "offered", "")
		c.showLocalTask(ctx, id)
		return err
	}
	c.setLocalStateIf(id, "answering", "closed", "已拒绝，日常助手会告诉你可以改派到云端或稍后再说。")
	c.showLocalTask(ctx, id)
	return nil
}

// restartLocalTask is a run button on a task a restart interrupted: it was
// accepted here already, so it starts again in the workspace picked, in a
// session of its own, without answering Cloister again. The earlier
// session is cancelled first if the stream's refresh could not.
func (c *Core) restartLocalTask(ctx context.Context, id, ws string) error {
	c.mu.Lock()
	t := c.st.LocalTasks[id]
	if t == nil || t.State != "offered" || !t.Interrupted {
		c.mu.Unlock()
		return errors.New("这个请求已经处理过了")
	}
	ok := false
	for _, w := range c.localWorkspaces() {
		ok = ok || w.AlcoveID == ws
	}
	if !ok {
		c.mu.Unlock()
		return errors.New("这个文件夹已经不是组织工作区了")
	}
	oldWS, oldSession, halted := t.Workspace, t.session(), t.Halted
	t.Workspace, t.Halted = ws, true
	c.save()
	c.mu.Unlock()
	if !halted && oldWS != "" {
		if _, err := c.h.SessionCancel(ctx, oldWS, oldSession); err != nil {
			c.logf("warn", "local task %s: cancelling the interrupted session: %v", id, err)
		}
	}
	c.startLocalTask(ctx, id)
	return nil
}

// startLocalTask starts an accepted task's worker session in the workspace
// the user picked. A task withdrawn meanwhile (stop while answering) or
// started already is left alone. started is queued before the prompt, so
// a terminal event from an early idle notice always comes after it.
func (c *Core) startLocalTask(ctx context.Context, id string) {
	c.mu.Lock()
	t := c.st.LocalTasks[id]
	if t == nil || (t.State != "offered" && t.State != "answering") || t.Workspace == "" {
		c.mu.Unlock()
		return
	}
	if t.CloudTask != "" {
		// Accepted as the cloud task dispatched for it: nothing runs here.
		t.State, t.Note = "cloud", ""
		c.save()
		c.mu.Unlock()
		c.showLocalTask(ctx, id)
		return
	}
	started := id + ":started"
	if t.Interrupted {
		// Run again after a restart: a session of its own.
		t.Run++
		t.Interrupted, t.Halted = false, false
		started = fmt.Sprintf("%s:started:%d", id, t.Run)
	}
	t.State, t.Note = "running", ""
	ws, session, prompt := t.Workspace, t.session(), workerPrompt(t)
	t.Outbox = append(t.Outbox, map[string]any{"id": started, "kind": "started", "sessionRef": session})
	c.save()
	c.mu.Unlock()
	if _, err := c.h.SessionPrompt(ctx, ws, session, prompt); err != nil {
		c.logf("warn", "local task %s: starting in %s: %v", id, ws, err)
		c.mu.Lock()
		running := t.State == "running"
		c.mu.Unlock()
		if running {
			c.finishLocalTask(id, map[string]any{"kind": "failed", "reason": "没能在本机启动：" + err.Error()}, "没能在本机启动："+err.Error())
		}
	} else {
		c.spawn(func() { c.flushLocalUpdates(context.Background()) })
	}
	c.showLocalTask(ctx, id)
}

// localTaskToCloud is a card's "派到云端" button: dispatch the work as a
// cloud task on the org workspace ws, then answer with it. If the answer
// does not take (another device answered, it expired), the task goes too:
// nobody would follow it.
func (c *Core) localTaskToCloud(ctx context.Context, id, ws string) error {
	c.mu.Lock()
	t := c.st.LocalTasks[id]
	if t.CloudTask != "" && ws != t.Workspace {
		c.mu.Unlock()
		return errors.New("已经在另一个组织工作区上派出云端任务")
	}
	w := c.st.Workspaces[ws]
	if _, known := c.known[ws]; w == nil || w.Removed || !known {
		c.mu.Unlock()
		return errors.New("这个文件夹已经不是组织工作区了")
	}
	if t.TicketID == "" {
		c.mu.Unlock()
		return errors.New("组织服务的版本太旧，不能把日常助手派来的任务派到云端")
	}
	t.State, t.Note, t.Workspace = "answering", "", ws
	task, cloudWS, prompt, name, ticket := t.CloudTask, w.CloudID, cloudWorkerPrompt(t), t.Title, t.TicketID
	c.save()
	c.mu.Unlock()
	c.showLocalTask(ctx, id)
	back := func(note string) {
		c.setLocalStateIf(id, "answering", "offered", note)
		c.showLocalTask(ctx, id)
	}
	if task == "" {
		var err error
		// Tied to the card in the same save as the task's lease: a stop in
		// between would leave a task holding the workspace that the card
		// knows nothing of.
		// A card closed meanwhile (expired, withdrawn, taken elsewhere)
		// gets no task: it goes to the ones to cancel.
		link := func(task string) {
			if t.State == "answering" {
				t.CloudTask = task
			} else if !slices.Contains(c.st.Unlinked, task) {
				c.st.Unlinked = append(c.st.Unlinked, task)
			}
		}
		if task, err = c.dispatchTask(ctx, ws, prompt, "standard", ticket, name, link); err != nil {
			back("")
			return err
		}
		c.mu.Lock()
		closed := t.CloudTask != task
		c.mu.Unlock()
		if closed {
			c.cancelUnlinked(ctx)
			c.showLocalTask(ctx, id)
			return nil
		}
	}
	err := c.call(ctx, func(tok string) error {
		return c.client().LocalTaskAnswer(ctx, tok, id, true, cloudWS, task, "")
	})
	c.mu.Lock()
	ours := t.AcceptedHere
	c.mu.Unlock()
	if ours || err == nil {
		c.startLocalTask(ctx, id) // moves it to "cloud"
		return nil
	}
	if s := cloister.Status(err); s < 400 || s >= 500 {
		// Not known to have failed (no response, or Cloister's own error):
		// Cloister may have taken it. Keep the task; the card retries the
		// same answer, and a settled event for it starts the cloud state.
		back("确认没有送到组织服务，云端任务已派出，请重试。")
		return err
	}
	// Refused: not linked, the task would run for nobody.
	c.mu.Lock()
	c.unlinkLocked(t)
	c.save()
	c.mu.Unlock()
	c.cancelUnlinked(ctx)
	if cloister.Status(err) == 409 {
		c.setLocalStateIf(id, "answering", "closed", "这个请求已经由别的设备处理，或者已经过期；刚派出的云端任务已取消。")
		c.showLocalTask(ctx, id)
		return nil
	}
	back("")
	return err
}

// unlinkLocked moves the card's cloud task to the ones to cancel (c.mu
// held; the caller saves).
func (c *Core) unlinkLocked(t *LocalTask) {
	if t.CloudTask != "" && !slices.Contains(c.st.Unlinked, t.CloudTask) {
		c.st.Unlinked = append(c.st.Unlinked, t.CloudTask)
	}
	t.CloudTask = ""
}

// cancelUnlinked cancels the cloud tasks no card stands for. One stays on
// the list until Cloister has cancelled it, or answers that it has ended
// already (409) or is not there (404); the rest are tried again on the
// next connect.
func (c *Core) cancelUnlinked(ctx context.Context) {
	c.mu.Lock()
	ids := slices.Clone(c.st.Unlinked)
	c.mu.Unlock()
	for _, id := range ids {
		err := c.call(ctx, func(tok string) error { return c.client().TaskControl(ctx, tok, id, "cancel", nil) })
		if s := cloister.Status(err); err != nil && s != 409 && s != 404 {
			c.logf("warn", "cancelling unlinked cloud task %s (will retry): %v", id, err)
			continue
		}
		c.mu.Lock()
		c.st.Unlinked = slices.DeleteFunc(c.st.Unlinked, func(x string) bool { return x == id })
		c.save()
		c.mu.Unlock()
	}
}

// cloudWorkerPrompt is the cloud task's prompt: the same material as a local
// worker's, for a worker in the org's cloud sandbox.
func cloudWorkerPrompt(t *LocalTask) string {
	return "你在为组织的日常 bot 执行一项任务，用户把它派到了组织的云端沙盒（云端任务）。下面是 bot 给的任务材料（JSON，包含任务说明、起因消息和权限限制，请遵守其中的限制）。\n\n" +
		"做完后用一段话汇报结果，这段话会交回 bot；如果做不了或需要人决定，也直接说明原因和需要什么。\n\n```json\n" + t.Prompt + "\n```"
}

// interruptedLocalTasks takes back tasks that were running when the
// sidecar stopped: Alcove's idle notice for their session went nowhere
// (New). They are offered again, already accepted here, until the user runs
// them again or stops them; the bot hears that the task waits for the user.
// Their cards are refreshed once the stream is up (refreshLocalCards, which
// also cancels a session still running from before).
func (c *Core) interruptedLocalTasks() {
	for id, t := range c.st.LocalTasks {
		if t.State == "running" {
			t.State, t.Note = "offered", ""
			t.Interrupted, t.Halted = true, false
			t.Interrupts++
			t.Outbox = append(t.Outbox, map[string]any{"id": fmt.Sprintf("%s:interrupted:%d", id, t.Interrupts), "kind": "report", "final": false, "state": "blocked",
				"text":     "这台设备上的 Alcove 重启，本机任务中断了。",
				"question": "任务在 Alcove 重启时中断了，在这台设备的任务卡片上点运行可以重新开始。"})
		} else if t.State == "answering" {
			t.State = "offered"
		}
	}
}

// setLocalStateIf moves a task from one state to another; a task that
// moved on meanwhile (stopped, settled elsewhere) keeps its state.
func (c *Core) setLocalStateIf(id, from, state, note string) {
	c.mu.Lock()
	if t := c.st.LocalTasks[id]; t != nil && t.State == from {
		t.State, t.Note = state, note
		c.save()
	}
	c.mu.Unlock()
}

// workerPrompt is the worker session's first message.
func workerPrompt(t *LocalTask) string {
	return "你在为组织的日常 bot 执行一项交给这台设备的任务（本机任务）。下面是 bot 给的任务材料（JSON，包含任务说明、起因消息和权限限制，请遵守其中的限制）。\n\n" +
		"做完后用一段话汇报结果，这段话会原样交回 bot；如果做不了或需要人决定，也直接说明原因和需要什么。\n\n```json\n" + t.Prompt + "\n```"
}

// stopLocalTask is the card's stop button: the user ends the task here.
func (c *Core) stopLocalTask(ctx context.Context, id string) error {
	c.mu.Lock()
	t := c.st.LocalTasks[id]
	ws, session := t.Workspace, t.session()
	t.Interrupted, t.Halted = false, false
	t.State, t.Note, t.Stopped = "done", "你在本机停止了这个任务。", true
	t.Outbox = append(t.Outbox, map[string]any{"id": id + ":ended", "kind": "ended", "reason": "用户在本机停止了任务"})
	c.save()
	c.mu.Unlock()
	if _, err := c.h.SessionCancel(ctx, ws, session); err != nil {
		c.logf("warn", "local task %s: cancel: %v", id, err)
	}
	c.spawn(func() { c.flushLocalUpdates(context.Background()) })
	c.showLocalTask(ctx, id)
	return nil
}

// SessionIdle is Alcove's onSessionIdle for this plugin's sessions.
func (c *Core) SessionIdle(ev alcove.SessionIdle) {
	if c.projectSessionIdle(ev) {
		return
	}
	id, ok := strings.CutPrefix(ev.SessionID, "task-")
	if !ok {
		return
	}
	id, _, _ = strings.Cut(id, "@")
	c.mu.Lock()
	t := c.st.LocalTasks[id]
	if t == nil || t.State != "running" || t.Stopped || ev.SessionID != t.session() {
		c.mu.Unlock()
		return
	}
	t.Turns++
	n := t.Turns
	c.mu.Unlock()
	if ev.Error != "" {
		c.finishLocalTask(id, map[string]any{"kind": "failed", "reason": clip(ev.Error, 1900)}, "本机运行失败："+ev.Error)
	} else {
		text := ev.Text
		if strings.TrimSpace(text) == "" {
			text = "（worker 没有给出文字汇报）"
		}
		c.finishLocalTask(id, map[string]any{"id": fmt.Sprintf("%s:r%d", id, n), "kind": "report", "text": text, "final": true, "state": "ready"}, "已完成，结果已交回日常助手。")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	c.showLocalTask(ctx, id)
}

// finishLocalTask ends a running task with one last worker event.
func (c *Core) finishLocalTask(id string, ev map[string]any, note string) {
	if ev["id"] == nil {
		ev["id"] = id + ":" + ev["kind"].(string)
	}
	c.mu.Lock()
	if t := c.st.LocalTasks[id]; t != nil {
		t.State, t.Note = "done", note
	}
	c.save()
	c.mu.Unlock()
	c.queueLocalUpdate(id, ev)
}

func (c *Core) queueLocalUpdate(id string, ev map[string]any) {
	c.mu.Lock()
	if t := c.st.LocalTasks[id]; t != nil {
		t.Outbox = append(t.Outbox, ev)
		c.save()
	}
	c.mu.Unlock()
	c.spawn(func() { c.flushLocalUpdates(context.Background()) })
}

// flushLocalUpdates posts queued worker events, oldest task first; what
// fails for a passing reason stays for the next try (next event, or the
// next time the stream connects).
func (c *Core) flushLocalUpdates(ctx context.Context) {
	c.localMu.Lock()
	defer c.localMu.Unlock()
	for {
		c.mu.Lock()
		var t *LocalTask
		for _, x := range c.st.LocalTasks {
			if len(x.Outbox) > 0 && (t == nil || x.At.Before(t.At)) {
				t = x
			}
		}
		if t == nil {
			c.mu.Unlock()
			return
		}
		id, ev := t.ID, t.Outbox[0]
		c.mu.Unlock()
		err := c.call(ctx, func(tok string) error { return c.client().LocalTaskUpdate(ctx, tok, id, ev) })
		if s := cloister.Status(err); err != nil && s != 403 && s != 404 && s != 400 {
			c.logf("warn", "local task %s: reporting %v: %v", id, ev["kind"], err)
			return
		} else if err != nil {
			c.logf("warn", "local task %s: Cloister refused %v: %v", id, ev["kind"], err)
		}
		c.mu.Lock()
		if t := c.st.LocalTasks[id]; t != nil && len(t.Outbox) > 0 {
			t.Outbox = t.Outbox[1:]
			c.save()
		}
		c.mu.Unlock()
	}
}

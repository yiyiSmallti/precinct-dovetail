package core

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	alcove "github.com/yiyiSmallti/precinct-dovetail/sdk/alcove-plugin-go"

	"github.com/yiyiSmallti/precinct-dovetail/plugins/alcove/cloister/internal/cloister"
)

// Cloud tasks (architecture 4.5): the device syncs, hands the workspace
// lease to a task in the org's cloud sandbox and stays read-only; the
// task's events show as a card in the cloister view with its controls;
// when the task pauses or ends the lease comes back and the result is
// pulled into the folder.

// CloudTask is a task this device dispatched or follows.
type CloudTask struct {
	ID        string `json:"id"`
	Workspace string `json:"workspace"` // Alcove workspace id
	Title     string `json:"title"`
	State     string `json:"state"`
	LastSeq   int    `json:"last_seq"`
	Summary   string `json:"summary,omitempty"`
	// Approval and Question are the open request, if any.
	Approval *TaskApproval `json:"approval,omitempty"`
	Question *TaskQuestion `json:"question,omitempty"`
	// Blocked is why the task is stuck (a blocked event), until it moves on.
	Blocked string `json:"blocked,omitempty"`
}

type TaskApproval struct {
	ID, Action, Detail string
}

type TaskQuestion struct {
	ID, Prompt string
	Options    []string
}

const taskCardPrefix = "task-"

func terminal(state string) bool {
	return state == "finished" || state == "failed" || state == "cancelled"
}

func title(prompt string) string {
	t := strings.TrimSpace(strings.SplitN(prompt, "\n", 2)[0])
	if utf8.RuneCountInString(t) > 40 {
		t = string([]rune(t)[:40]) + "…"
	}
	return t
}

// dispatch syncs the workspace and starts a cloud task on it (the
// workspace's own "派到云端" button).
func (c *Core) dispatch(ctx context.Context, id, prompt, tier string, env *cloister.CloudEnvironment) error {
	prompt = strings.TrimSpace(prompt)
	if prompt == "" {
		return errors.New("先填写要云端完成的任务")
	}
	task, err := c.dispatchTask(ctx, id, prompt, tier, "", title(prompt), nil, env)
	if err != nil {
		return err
	}
	// Dispatched from the settings page: say where the task's card is.
	c.post(alcove.InboxItem{ID: dispatchedPrefix + task, Kind: "message", Text: "已派到云端：" + title(prompt) + "。任务卡在日常助手的对话里，批准和暂停都在那里。"})
	return nil
}

// dispatchedPrefix starts the id of the notice that a task was dispatched.
const dispatchedPrefix = "dispatched-"

// dispatchTask syncs the workspace and starts a cloud task on it; ticket is
// the bot's Ticket when the bot asked for the work (a local task card).
// It returns the task's id. link, if given, runs under c.mu in the same
// save that records the task and its lease, so whatever it ties to the task
// survives a stop right after the dispatch.
func (c *Core) dispatchTask(ctx context.Context, id, prompt, tier, ticket, name string, link func(task string), environment ...*cloister.CloudEnvironment) (string, error) {
	if tier != "large" {
		tier = "standard"
	}
	c.syncMu.Lock() // no sync may run between the revision and the hand-over
	defer c.syncMu.Unlock()
	rev, err := c.pushLocked(ctx, id)
	if err != nil {
		return "", err
	}
	c.mu.Lock()
	w := c.st.Workspaces[id]
	if w == nil || !w.holding() {
		c.mu.Unlock()
		return "", errReadOnly
	}
	req := cloister.TaskRequest{WorkspaceID: w.CloudID, Revision: rev, LeaseToken: w.LeaseToken, TicketID: ticket, Prompt: prompt, Tier: tier, DataClass: w.DataClass,
		MandateRef: map[string]any{"mandate_id": randID("mdt_"), "policy_version": max(c.st.PolicyVersion, 1), "strength": "explicit", "scope": "workspace:" + w.CloudID}}
	c.mu.Unlock()
	if len(environment) > 0 {
		req.CloudEnvironment = environment[0]
	}
	var ts cloister.TaskState
	err = c.call(ctx, func(tok string) error {
		var err error
		ts, err = c.client().CreateTask(ctx, tok, req)
		return err
	})
	if err != nil {
		return "", fmt.Errorf("派发云端任务：%w", err)
	}
	t := &CloudTask{ID: ts.TaskID, Workspace: id, Title: name, State: ts.State, Summary: "已派到云端（版本 " + strconv.Itoa(rev) + "）"}
	c.mu.Lock()
	if w := c.st.Workspaces[id]; w != nil {
		w.LeaseToken, w.Holder = "", cloister.Holder{Kind: "task", ID: ts.TaskID}
	}
	if c.st.Tasks == nil {
		c.st.Tasks = map[string]*CloudTask{}
	}
	if old := c.st.Tasks[ts.TaskID]; old == nil {
		c.st.Tasks[ts.TaskID] = t
	} else {
		t = old // the stream got there first
	}
	if link != nil {
		link(ts.TaskID)
	}
	c.save()
	c.mu.Unlock()
	// The task holds the workspace now: a runtime open on it here stops.
	c.leaseSettled(id)
	c.logf("info", "cloud task %s on %s revision %d", ts.TaskID, req.WorkspaceID, rev)
	// Events the stream delivered before the task was known were dropped:
	// read them now.
	c.catchUpTasks(ctx)
	c.showTask(ctx, ts.TaskID)
	c.refreshUI()
	return ts.TaskID, nil
}

// taskEvent applies one task event (task.event on the stream, or caught up
// after a reconnect); events at or below LastSeq are repeats.
func (c *Core) taskEvent(ctx context.Context, e *cloister.TaskEvent) {
	c.mu.Lock()
	t := c.st.Tasks[e.TaskID]
	if t == nil || e.Seq <= t.LastSeq {
		c.mu.Unlock()
		return
	}
	t.LastSeq = e.Seq
	if e.Summary != "" {
		t.Summary = e.Summary
	}
	switch e.Type {
	case "started", "resumed", "progress", "waiting", "report":
		// report: a worker's report (project tasks); its summary is the
		// event's.
		if !terminal(t.State) {
			t.State = "running"
		}
		t.Blocked = ""
	case "blocked":
		if !terminal(t.State) {
			t.State = "running"
		}
		t.Blocked = orDefault(strings.TrimSpace(e.Summary), "没有说明原因")
		if e.Error != nil && e.Error.Message != "" {
			t.Blocked = e.Error.Message
		}
	case "paused":
		t.State, t.Blocked = "paused", ""
	case "finished":
		t.State = "finished"
	case "failed":
		t.State = "failed"
		if e.Error != nil {
			t.Summary = e.Error.Message
		}
	case "dropped":
		t.State = "failed"
		t.Summary = "云端任务被中止了"
		if why := e.Summary; e.Error != nil && e.Error.Message != "" {
			t.Summary += "：" + e.Error.Message
		} else if why != "" {
			t.Summary += "：" + why
		}
	case "approval_request":
		if e.Approval != nil {
			t.Approval = &TaskApproval{ID: e.Approval.ApprovalID, Action: e.Approval.Action, Detail: e.Approval.Detail}
		}
	case "question":
		if e.Question != nil {
			t.Question = &TaskQuestion{ID: e.Question.QuestionID, Prompt: e.Question.Prompt, Options: e.Question.Options}
		}
	}
	if terminal(t.State) {
		t.Approval, t.Question, t.Blocked = nil, nil, ""
	}
	c.save()
	c.mu.Unlock()
	c.showTask(ctx, e.TaskID)
}

// catchUpTasks reads the events of unfinished tasks missed while offline.
func (c *Core) catchUpTasks(ctx context.Context) {
	c.mu.Lock()
	var open []string
	after := map[string]int{}
	for id, t := range c.st.Tasks {
		if !terminal(t.State) {
			open = append(open, id)
			after[id] = t.LastSeq
		}
	}
	c.mu.Unlock()
	for _, id := range open {
		var evs []cloister.TaskEvent
		err := c.call(ctx, func(tok string) error {
			var err error
			evs, err = c.client().TaskEvents(ctx, tok, id, after[id])
			return err
		})
		if err != nil {
			c.logf("debug", "task %s events: %v", id, err)
			continue
		}
		for i := range evs {
			c.taskEvent(ctx, &evs[i])
		}
	}
}

var taskStates = map[string]string{"pending": "排队中", "running": "运行中", "paused": "已暂停", "finished": "已完成", "failed": "失败", "cancelled": "已取消"}

// showTask posts or updates a task's card.
func (c *Core) showTask(ctx context.Context, id string) {
	c.mu.Lock()
	t := c.st.Tasks[id]
	if t == nil {
		c.mu.Unlock()
		return
	}
	ws := t.Workspace
	if w := c.st.Workspaces[t.Workspace]; w != nil {
		ws = w.Name
	}
	state := taskStates[t.State]
	if t.Blocked != "" {
		state = "卡住了"
	}
	body := fmt.Sprintf("组织工作区「%s」· %s\n\n%s", ws, state, t.Summary)
	var actions []alcove.CardAction
	if t.Blocked != "" {
		body += "\n\n**云端任务卡住了：** " + t.Blocked + "\n可以点「暂停并拉回本机」，在本机的组织工作区里接着做；或者取消任务。"
	}
	switch {
	case t.Approval != nil:
		what, known := approvalAction(t.Approval.Action)
		body += "\n\n**需要你批准：** " + what
		if t.Approval.Detail != "" {
			body += "\n" + t.Approval.Detail
		} else if !known && strings.TrimSpace(t.Approval.Action) != "" {
			body += "\n具体操作：" + t.Approval.Action
		}
		actions = append(actions, alcove.CardAction{ID: "approve:" + t.Approval.ID, Label: "批准", Style: "primary"},
			alcove.CardAction{ID: "reject:" + t.Approval.ID, Label: "拒绝", Style: "danger"})
	case t.Question != nil:
		body += "\n\n**任务在问：** " + t.Question.Prompt
		for i, o := range t.Question.Options {
			actions = append(actions, alcove.CardAction{ID: fmt.Sprintf("answer:%s:%d", t.Question.ID, i), Label: o})
		}
		if len(t.Question.Options) == 0 {
			body += "\n（这个问题要用文字回答，卡片上没法输入。可以点「暂停并拉回本机」，在本机的组织工作区里接着做、把答案告诉它；或者取消任务。）"
		}
	}
	switch t.State {
	case "running", "pending":
		actions = append(actions, alcove.CardAction{ID: "pause", Label: "暂停并拉回本机"}, alcove.CardAction{ID: "cancel", Label: "取消", Style: "danger"})
	case "paused":
		actions = append(actions, alcove.CardAction{ID: "resume", Label: "继续在云端运行", Style: "primary"}, alcove.CardAction{ID: "cancel", Label: "取消", Style: "danger"})
	}
	card := &alcove.Card{Title: "云端任务：" + t.Title, Body: body, Actions: actions}
	if card.Actions == nil {
		card.Actions = []alcove.CardAction{}
	}
	c.mu.Unlock()
	if err := c.post(alcove.InboxItem{ID: taskCardPrefix + id, Kind: "card", Card: card}); err != nil {
		c.logf("warn", "task card %s: %v", id, err)
	}
}

// taskAction handles a task card's button.
func (c *Core) taskAction(ctx context.Context, id, action string) error {
	c.mu.Lock()
	t := c.st.Tasks[id]
	var q *TaskQuestion
	if t != nil && t.Question != nil {
		cp := *t.Question
		q = &cp
	}
	c.mu.Unlock()
	if t == nil {
		return fmt.Errorf("没有云端任务 %s", id)
	}
	op, arg, _ := strings.Cut(action, ":")
	var body any
	switch op {
	case "pause", "cancel":
	case "resume":
		body = map[string]any{}
	case "approve", "reject":
		op, body = "approve", map[string]string{"approval_id": arg, "decision": op}
	case "answer":
		qid, idx, _ := strings.Cut(arg, ":")
		i, _ := strconv.Atoi(idx)
		if q == nil || q.ID != qid || i < 0 || i >= len(q.Options) {
			return errors.New("这个问题已经回答过了")
		}
		body = map[string]string{"question_id": qid, "answer": q.Options[i]}
	default:
		return fmt.Errorf("未知的任务操作 %s", action)
	}
	if err := c.call(ctx, func(tok string) error { return c.client().TaskControl(ctx, tok, id, op, body) }); err != nil {
		return err
	}
	c.mu.Lock()
	if t := c.st.Tasks[id]; t != nil {
		switch op {
		// Only the request this action answered: the next one may have
		// arrived on the stream already.
		case "approve":
			if t.Approval != nil && t.Approval.ID == arg {
				t.Approval = nil
			}
		case "answer":
			if t.Question != nil && q != nil && t.Question.ID == q.ID {
				t.Question = nil
			}
		case "cancel":
			t.State, t.Approval, t.Question = "cancelled", nil, nil
		}
		c.save()
	}
	c.mu.Unlock()
	c.showTask(ctx, id)
	// pause and resume: the state follows from the events and lease.changed.
	if op == "pause" || op == "cancel" {
		c.spawn(func() { c.refreshTask(id) })
	}
	return nil
}

// refreshTask re-reads a task's state a little later (pause and cancel
// settle asynchronously).
func (c *Core) refreshTask(id string) {
	time.Sleep(2 * time.Second)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var ts cloister.TaskState
	if err := c.call(ctx, func(tok string) error {
		var err error
		ts, err = c.client().Task(ctx, tok, id)
		return err
	}); err != nil {
		return
	}
	c.mu.Lock()
	if t := c.st.Tasks[id]; t != nil && ts.State != "" {
		t.State = ts.State
		c.save()
	}
	c.mu.Unlock()
	c.catchUpTasks(ctx)
	c.showTask(ctx, id)
}

// approvalActions are the plain words for the actions a cloud task asks
// approval for, by their internal name (lower case, "_" for spaces, dots
// and dashes).
var approvalActions = map[string]string{
	"git_push":        "把代码推送到远程仓库",
	"push":            "把改动推送出去",
	"bash":            "运行一条命令",
	"shell":           "运行一条命令",
	"exec":            "运行一条命令",
	"command":         "运行一条命令",
	"run_command":     "运行一条命令",
	"write":           "修改文件",
	"edit":            "修改文件",
	"write_file":      "修改文件",
	"file_write":      "修改文件",
	"delete":          "删除文件",
	"delete_file":     "删除文件",
	"rm":              "删除文件",
	"network":         "访问网络",
	"fetch":           "访问网络",
	"web_fetch":       "访问网络",
	"webfetch":        "访问网络",
	"http":            "访问网络",
	"send_message":    "发送消息",
	"message":         "发送消息",
	"send_email":      "发送邮件",
	"email":           "发送邮件",
	"install":         "安装软件包",
	"package_install": "安装软件包",
	"deploy":          "部署",
	"publish":         "发布",
}

// approvalAction is how a card names the action a cloud task wants
// approved: the plain words for a known internal name, the task's own words
// when they are Chinese, else a general phrase (known is false then).
func approvalAction(action string) (what string, known bool) {
	a := strings.TrimSpace(action)
	key := strings.NewReplacer(" ", "_", ".", "_", "-", "_").Replace(strings.ToLower(a))
	if w, ok := approvalActions[key]; ok {
		return w, true
	}
	for _, r := range a {
		if unicode.Is(unicode.Han, r) {
			return a, true
		}
	}
	return "云端任务要做一个需要你确认的操作", false
}

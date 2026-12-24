package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/yiyiSmallti/precinct-dovetail/sdk/alcove-plugin-go/jsonrpc"
)

// Local tasks (task.local): work the engine hands off that needs files or
// commands runs in one of the person's own workspaces, which they pick in
// Alcove (Config.StartTask). The engine's task.launch is taken at once and
// the question asked in the background, for as long as the person takes;
// a launch still unanswered when the sidecar restarts is asked again (Alcove
// keeps the answer already given). The accepted task runs as this plugin's
// session in that workspace; each time it goes idle its last answer goes
// back as the worker's report, follow-ups are prompted into the same
// session, stop cancels it. Events for the engine are queued in the state
// and sent until it acknowledged them (task.update), starting it if needed.

// TaskRequest is what the person is asked (Config.StartTask).
type TaskRequest struct {
	ID, Title, Prompt, Detail, Origin string
	Executor, Worktree, ReuseOf       string
	// Base is the worktree's start: "" (HEAD) or "remote-default".
	Base string
	// CardID and Bot are a coding task's card and the bot holding it.
	CardID, Bot string
	// ReviewCard identifies the dispatcher without granting workspace access.
	ReviewCard string
}

// TaskStart is their answer.
type TaskStart struct {
	Accepted        bool
	Workspace, Name string // the workspace's id and name
	Session         string
	Reason          string
	// BaseSHA, WorktreePath and Branch describe the task's worktree.
	BaseSHA, WorktreePath, Branch string
}

// TaskUpdate is one task.update for the engine.
type TaskUpdate struct {
	TaskID   string         `json:"taskId"`
	TicketID string         `json:"ticketId"`
	Event    map[string]any `json:"event"`
}

type localTask struct {
	ID       string `json:"id"`
	TicketID string `json:"ticketId"`
	Title    string `json:"title"`
	Prompt   string `json:"prompt"`
	Origin   string `json:"origin,omitempty"`
	// Executor and Worktree are the engine's pick (ADR 0008), passed to
	// Alcove's task.start; ReuseOf is the earlier task whose workspace and
	// worktree this one continues.
	Executor string `json:"executor,omitempty"`
	Worktree string `json:"worktree,omitempty"`
	ReuseOf  string `json:"reuseOf,omitempty"`
	// SessionTask is the original Alcove task that owns the workspace grant.
	// Later assignment ids only route events and never create Alcove sessions.
	SessionTask string `json:"sessionTask,omitempty"`
	// A restart or user stop left the session intact for an explicit retry.
	Interrupted bool `json:"interrupted,omitempty"`
	// Continues is the interrupted task whose session this one goes on in.
	Continues string `json:"continues,omitempty"`
	// Base is the worktree's start (task.start base); Brief marks a
	// coding task, whose prompt is the executor's brief as it is, not
	// wrapped as the daily assistant's task material (ADR 0011 设计 2).
	Base  string `json:"base,omitempty"`
	Brief bool   `json:"brief,omitempty"`
	// Handovers counts onTaskHandover notices, for their event ids.
	Handovers int       `json:"handovers,omitempty"`
	At        time.Time `json:"at"`
	// State: asking | running (a turn is under way) | idle (reported, may
	// take input) | declined | stopped | failed.
	State     string `json:"state"`
	Workspace string `json:"workspace,omitempty"`
	Session   string `json:"session,omitempty"`
	Turns     int    `json:"turns,omitempty"`
	// Last is when its last turn ended: a task left idle that long is
	// dropped like a finished one (state.go).
	Last time.Time `json:"last,omitempty"`
	// Inputs are the task.input ids delivered, newest last: a resent one
	// is not prompted again.
	Inputs []string `json:"inputs,omitempty"`
	// Cancelling is set while a stopped task's session was not cancelled
	// yet; task.stop fails until it is, so the engine sends it again.
	Cancelling bool `json:"cancelling,omitempty"`
	// Card is the board card the task works on (ADR 0012): its turns can
	// ask the person (cardReport).
	Card string `json:"card,omitempty"`
}

// inputsKeep caps the input ids remembered per task.
const inputsKeep = 50

func (t *localTask) finished() bool {
	return t.State == "declined" || t.State == "stopped" || t.State == "failed"
}

// localTasks reports whether this host runs local tasks.
func (h *Host) localTasks() bool { return h.cfg.StartTask != nil }

// resumeTasks runs at Start: unanswered launches are asked again; a task
// whose turn was under way when the sidecar stopped lost Alcove's idle
// notice, so it ends as failed and its turn, which may still be running in
// the workspace, is cancelled. The session stays, and a retry goes on in it.
func (h *Host) resumeTasks() {
	h.mu.Lock()
	defer h.mu.Unlock()
	for id, t := range h.st.Tasks {
		switch t.State {
		case "asking":
			if h.localTasks() {
				go h.ask(id)
			}
		case "running":
			t.State, t.Cancelling, t.Interrupted = "failed", true, true
			reason := "助手在任务运行时重启了，这一轮中断，没有做完。"
			if !t.Brief {
				reason += "工作区里的会话还在，重试会在原会话里接着做。"
			}
			h.queueTaskLocked(t, "interrupted", map[string]any{"kind": "failed", "reason": reason})
		}
		if t.Cancelling && h.localTasks() {
			go h.cancelLeft(id)
		}
	}
	h.saveLocked()
}

// cancelLeft cancels the session of a task that ended while its session
// may still run, retrying until Alcove takes it. Cancelling stays in the
// state meanwhile, so a restart tries again and task.stop fails until done.
func (h *Host) cancelLeft(id string) {
	for wait := 5 * time.Second; ; wait = min(wait*2, 5*time.Minute) {
		h.mu.Lock()
		t := h.st.Tasks[id]
		if t == nil || !t.Cancelling {
			h.mu.Unlock()
			return
		}
		h.mu.Unlock()
		h.taskOp.Lock()
		err := h.cancelTurn(h.ctx, t)
		h.taskOp.Unlock()
		if err == nil {
			return
		}
		h.logf("warn", "local task %s: cancelling its session: %v", id, err)
		select {
		case <-h.ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

// cancelTurn cancels t's session if that is still due. The caller holds
// taskOp, so whoever waited for it does not cancel a second time, when a
// retry may already be going on in the session.
func (h *Host) cancelTurn(ctx context.Context, t *localTask) error {
	h.mu.Lock()
	due, ws, sid := t.Cancelling, t.Workspace, t.Session
	h.mu.Unlock()
	if !due {
		return nil
	}
	if err := h.cfg.CancelTask(ctx, ws, sid); err != nil {
		return err
	}
	h.mu.Lock()
	t.Cancelling = false
	h.saveLocked()
	h.mu.Unlock()
	return nil
}

func (h *Host) queueTaskLocked(t *localTask, suffix string, ev map[string]any) {
	ev["id"] = t.ID + ":" + suffix
	h.st.TaskEvents = append(h.st.TaskEvents, TaskUpdate{TaskID: t.ID, TicketID: t.TicketID, Event: ev})
	h.poke()
}

func (t *localTask) grantID() string {
	if t.SessionTask != "" {
		return t.SessionTask
	}
	return t.ID
}

// resumeLocked transfers event ownership without calling task.start, posting
// a second start receipt or replaying the original prompt. The engine sends
// the follow-up through task.input after the durable acknowledgement.
func (h *Host) resumeLocked(task *localTask, previous string) (any, error) {
	old := h.st.Tasks[previous]
	if old == nil || old.State != "idle" || old.Cancelling || old.Session == "" || old.Workspace == "" ||
		old.TicketID != task.TicketID || old.Executor != task.Executor || old.Worktree != task.Worktree ||
		old.Origin != task.Origin || old.Card != task.Card || old.Brief || task.Brief || h.cfg.PromptTask == nil {
		return map[string]any{"accepted": false, "reason": "原会话不可接续，请检查原任务或手动重试"}, nil
	}
	// Retain a tombstone for replays and late stops addressed to the old
	// assignment. Only the new assignment can accept input for this session.
	task.State, task.Workspace, task.Session = "idle", old.Workspace, old.Session
	task.SessionTask = old.grantID()
	task.Inputs = slices.Clone(old.Inputs)
	old.State = "stopped"
	h.st.Tasks[task.ID] = task
	if err := h.saveLocked(); err != nil {
		delete(h.st.Tasks, task.ID)
		old.State = "idle"
		return nil, fmt.Errorf("saving resumed task: %w", err)
	}
	h.activity = h.cfg.Now()
	return task.taken(), nil
}

// continuesLocked is the interrupted task whose session task, a retry of
// previous, goes on in; nil when it needs a session of its own, such as on
// another executor.
func (h *Host) continuesLocked(task *localTask, previous string) *localTask {
	old := h.st.Tasks[previous]
	if old == nil || old.State != "failed" || !old.Interrupted || old.Session == "" || old.Workspace == "" ||
		old.TicketID != task.TicketID || old.Executor != task.Executor || old.Worktree != task.Worktree ||
		old.Origin != task.Origin || old.Card != task.Card || old.Brief || task.Brief || h.cfg.PromptTask == nil {
		return nil
	}
	return old
}

// continueTask prompts the interrupted session t goes on in, in place of
// task.start. A cancel of the cut-off turn that is still due goes first.
func (h *Host) continueTask(ctx context.Context, t *localTask, prompt string) (TaskStart, error) {
	h.taskOp.Lock()
	defer h.taskOp.Unlock()
	h.mu.Lock()
	old := h.st.Tasks[t.Continues]
	h.mu.Unlock()
	if old == nil {
		return TaskStart{}, errors.New("原会话的记录已不在")
	}
	if err := h.cancelTurn(ctx, old); err != nil {
		return TaskStart{}, err
	}
	h.mu.Lock()
	delete(h.early, old.Session) // the cut-off turn's end, not this one's
	h.mu.Unlock()
	if err := h.cfg.PromptTask(ctx, old.Workspace, old.Session, continuePrompt(prompt)); err != nil {
		return TaskStart{}, err
	}
	return TaskStart{Accepted: true, Workspace: old.Workspace, Session: old.Session}, nil
}

// launch is the engine's task.launch.
func (h *Host) launch(raw json.RawMessage) (any, error) {
	var q struct {
		TaskID   string `json:"taskId"`
		TicketID string `json:"ticketId"`
		Prompt   string `json:"prompt"`
		Title    string `json:"title"`
		Origin   string `json:"origin"`
		Executor string `json:"executor"`
		Parent   string `json:"parent"`
		ResumeOf string `json:"resumeOf"`
		RetryOf  string `json:"retryOf"`
		Worktree *struct {
			Name  string `json:"name"`
			Reuse string `json:"reuse,omitempty"`
		} `json:"worktree"`
		Base  string `json:"base"`
		Brief bool   `json:"brief"`
		// CardID is a coding task's board card (ADR 0012 B6).
		CardID string `json:"cardId"`
	}
	if err := json.Unmarshal(raw, &q); err != nil || q.TaskID == "" || q.TicketID == "" || q.Prompt == "" {
		return nil, fmt.Errorf("task.launch needs taskId, ticketId and prompt")
	}
	if q.Title == "" {
		q.Title = "助手派的任务"
	}
	origin := q.Origin
	if origin != "schedule" {
		origin = "daily"
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if t := h.st.Tasks[q.TaskID]; t != nil {
		return t.taken(), nil
	}
	task := &localTask{ID: q.TaskID, TicketID: q.TicketID, Title: q.Title, Prompt: q.Prompt, Origin: origin, At: h.cfg.Now(), State: "asking",
		Executor: q.Executor, Base: q.Base, Brief: q.Brief, Card: h.promptCardLocked(q.Prompt)}
	if q.Brief && q.CardID != "" {
		task.Card = q.CardID
	}
	if q.ResumeOf != "" {
		if q.Worktree != nil {
			task.Worktree = q.Worktree.Name
		}
		return h.resumeLocked(task, q.ResumeOf)
	}
	// One confirmation per Ticket tree (ADR 0008): a sub-Ticket, or a relaunch, continues in the
	// workspace a task of the same tree was already given.
	if q.Parent != "" {
		if h.panelTickets == nil {
			h.panelTickets = make(map[string]string)
		}
		h.panelTickets[q.TicketID] = q.Parent
	}
	task.ReuseOf = h.treeStartedLocked(q.TaskID, q.TicketID)
	if q.Worktree != nil {
		task.Worktree = q.Worktree.Name
		// reuse names the sibling ticket whose worktree this one continues;
		// Alcove's reuseOf is that ticket's latest task Alcove started (ADR 0008).
		if q.Worktree.Reuse != "" {
			var latest *localTask
			for _, other := range h.st.Tasks {
				if other.TicketID == q.Worktree.Reuse && other.Workspace != "" && (latest == nil || other.At.After(latest.At)) {
					task.ReuseOf, latest = other.grantID(), other
				}
			}
		}
	}
	if old := h.continuesLocked(task, q.RetryOf); old != nil {
		task.Continues, task.SessionTask, task.ReuseOf = old.ID, old.grantID(), old.grantID()
	}
	h.st.Tasks[q.TaskID] = task
	if err := h.saveLocked(); err != nil {
		delete(h.st.Tasks, q.TaskID)
		return map[string]any{"accepted": false, "reason": "the host could not store the task"}, nil
	}
	h.activity = h.cfg.Now()
	go h.ask(q.TaskID)
	return task.taken(), nil
}

// taken is task.launch's answer for a stored task. One still being asked
// about has not started, and the engine must not say that it runs: it waits
// for the person's workspace, or only for its executor to come up.
func (t *localTask) taken() map[string]any {
	res := map[string]any{"accepted": true}
	if t.State == "asking" {
		res["awaits"] = "workspace"
		if t.ReuseOf != "" || t.Brief && t.Card != "" {
			res["awaits"] = "start"
		}
	}
	return res
}

// treeRootLocked is the top Ticket of ticket's tree, as ticket.changed and
// task.launch told the parents.
func (h *Host) treeRootLocked(ticket string) string {
	for i := 0; i < 16; i++ {
		p := h.panelTickets[ticket]
		if p == "" {
			break
		}
		ticket = p
	}
	return ticket
}

// treeStartedLocked is a task of ticket's tree other than self that already
// has a workspace, or "". One whose executor did not start counts last: the
// person did choose its workspace, which Alcove kept with the task's grant.
func (h *Host) treeStartedLocked(self, ticket string) string {
	root := h.treeRootLocked(ticket)
	var unstarted *localTask
	for id, other := range h.st.Tasks {
		if id == self || h.treeRootLocked(other.TicketID) != root {
			continue
		}
		if other.Workspace != "" {
			return other.grantID()
		}
		if other.State == "failed" && (unstarted == nil || other.At.After(unstarted.At)) {
			unstarted = other
		}
	}
	if id := h.st.TreeTasks[root]; id != "" || unstarted == nil {
		return id
	}
	return unstarted.grantID()
}

// rememberTreeLocked records t as its tree's confirmed task, if none is yet.
func (h *Host) rememberTreeLocked(t *localTask) {
	root := h.treeRootLocked(t.TicketID)
	if h.st.TreeTasks == nil {
		h.st.TreeTasks = map[string]string{}
	}
	if h.st.TreeTasks[root] == "" {
		h.st.TreeTasks[root] = t.grantID()
	}
}

// treeAskingLocked reports whether another task of t's tree is being asked
// about: one actually asking the person, or one also waiting whose id sorts
// first (so two waiting siblings never wait for each other).
func (h *Host) treeAskingLocked(id string, t *localTask) bool {
	root := h.treeRootLocked(t.TicketID)
	for oid, oticket := range h.starting {
		// Inside task.start: the answer may give the tree its workspace, even if the task was stopped meanwhile.
		if oid != id && h.treeRootLocked(oticket) == root {
			return true
		}
	}
	for oid := range h.asking {
		o := h.st.Tasks[oid]
		if oid == id || o == nil || h.treeRootLocked(o.TicketID) != root {
			continue
		}
		if !h.treeWaiting[oid] || oid < id {
			return true
		}
	}
	return false
}

func (h *Host) wakeTreeLocked() {
	if h.treeWake != nil {
		close(h.treeWake)
		h.treeWake = nil
	}
}

// ask asks the person where to run a task and starts it there. One
// confirmation per Ticket tree (ADR 0008): a later task of the tree waits for
// an earlier one still being asked, then continues in its workspace.
func (h *Host) ask(id string) {
	h.mu.Lock()
	t := h.st.Tasks[id]
	if t == nil || t.State != "asking" {
		h.mu.Unlock()
		return
	}
	// A sibling may have completed task.start between launch and this goroutine.
	if t.ReuseOf == "" {
		t.ReuseOf = h.treeStartedLocked(id, t.TicketID)
	}
	// Registered as asking while it waits, so its siblings see it.
	if _, ok := h.asking[id]; !ok {
		h.asking[id] = func() {}
	}
	for t.ReuseOf == "" && h.treeAskingLocked(id, t) {
		if h.treeWaiting == nil {
			h.treeWaiting = map[string]bool{}
		}
		h.treeWaiting[id] = true
		if h.treeWake == nil {
			h.treeWake = make(chan struct{})
		}
		wake := h.treeWake
		h.mu.Unlock()
		select {
		case <-h.ctx.Done():
		case <-wake:
		}
		h.mu.Lock()
		if h.ctx.Err() != nil || t.State != "asking" {
			delete(h.treeWaiting, id)
			delete(h.asking, id)
			h.wakeTreeLocked()
			h.mu.Unlock()
			return
		}
		t.ReuseOf = h.treeStartedLocked(id, t.TicketID)
	}
	delete(h.treeWaiting, id)
	ctx, cancel := context.WithCancel(h.ctx)
	h.asking[id] = cancel
	origin := t.Origin
	if origin == "" {
		origin = "daily"
	}
	req := TaskRequest{ID: id, Title: t.Title, Prompt: workerPrompt(t.Prompt, t.Card != "") + h.botRulesLocked(), Detail: taskDetail(t.Prompt), Origin: origin,
		Executor: t.Executor, Worktree: t.Worktree, ReuseOf: t.ReuseOf, Base: t.Base}
	if !t.Brief && h.cfg.OrgListener == nil && origin == "daily" {
		req.Bot, req.ReviewCard = h.cfg.BotID, t.Card
		if req.Bot == "" {
			req.Bot = "index"
		}
	}
	if t.Brief {
		req.Prompt, req.Detail = t.Prompt, clip(t.Prompt, 600)
		if h.cfg.BriefRules {
			req.Prompt += h.botRulesLocked()
		}
		// A coding task of a card runs where the card's workspace is,
		// without asking: the owner bound the card to it.
		if t.Card != "" && h.cfg.BotID != "" {
			req.CardID, req.Bot = t.Card, h.cfg.BotID
		}
	}
	if h.starting == nil {
		h.starting = map[string]string{}
	}
	h.starting[id] = t.TicketID
	continues := h.st.Tasks[t.Continues]
	h.mu.Unlock()
	var res TaskStart
	var err error
	if t.Continues != "" {
		res, err = h.continueTask(ctx, t, req.Prompt)
	} else {
		res, err = h.cfg.StartTask(ctx, req)
	}
	cancel()
	var others []ExecutorInfo
	if err != nil && h.cfg.Executors != nil {
		others, _ = h.cfg.Executors(h.ctx)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.wakeTreeLocked()
	delete(h.starting, id)
	delete(h.asking, id)
	if h.ctx.Err() != nil {
		return // closing: asked again on the next start
	}
	if t.State != "asking" {
		// Stopped meanwhile: a session that started all the same is
		// cancelled, or its worker would go on unseen. It is stored first,
		// so a failed cancel is retried, after a restart too.
		if err != nil && continues != nil {
			// The withdrawn prompt may have reached the session all the same.
			res, err = TaskStart{Accepted: true, Workspace: continues.Workspace, Session: continues.Session}, nil
		}
		if err == nil && res.Accepted && res.Session != "" {
			t.Workspace, t.Session, t.Cancelling = res.Workspace, res.Session, true
			h.rememberTreeLocked(t)
			h.saveLocked()
			go h.cancelLeft(id)
		}
		return
	}
	switch {
	case err != nil:
		t.State = "failed"
		why := err.Error()
		var refused *jsonrpc.Error
		if errors.As(err, &refused) {
			why = refused.Message // Alcove's own words, without the protocol's code
		}
		if t.Continues != "" {
			// Not marked Interrupted: the next retry gets a new session.
			why = "原来的会话接不上（" + why + "）。再试一次会新开一个会话"
		}
		h.unstartedLocked(t, "Alcove 没能在工作区里运行任务："+why, why, others)
		h.logf("warn", "local task %s: %v", id, err)
	case !res.Accepted:
		t.State = "declined"
		if res.Reason != "the user declined" && res.Reason != "the request was withdrawn" {
			// Alcove refused it itself, say a workspace that is not a git
			// repository for a coding task: its reason is the answer.
			h.unstartedLocked(t, "Alcove 没有开始这个任务："+res.Reason, res.Reason, nil)
			break
		}
		h.queueTaskLocked(t, "failed", map[string]any{"kind": "failed", "reason": "用户没有同意在工作区里执行这个任务（" + res.Reason + "）。"})
		if res.Reason == "the user declined" {
			// The person said no to the run: its ticket ends as stopped by
			// them, rather than wait on them on the panel (12-20).
			go h.dropDeclined(t.TicketID)
		}
	default:
		t.State, t.Workspace, t.Session = "running", res.Workspace, res.Session
		h.rememberTreeLocked(t)
		started := map[string]any{"kind": "started", "sessionRef": res.Session, "workspaceId": res.Workspace}
		if res.WorktreePath != "" {
			started["worktreePath"], started["branch"], started["baseSha"] = res.WorktreePath, res.Branch, res.BaseSHA
		}
		h.queueTaskLocked(t, "started", started)
		where := res.Name
		if where == "" {
			where = res.Workspace
		}
		text := fmt.Sprintf("已在工作区「%s」开始：%s。进展在那个工作区的任务里看，做完我会告诉你。", where, t.Title)
		if t.Continues != "" {
			text = fmt.Sprintf("已在原来的会话里接着做：%s。做完我会告诉你。", t.Title)
		}
		h.st.Notices = append(h.st.Notices, notice{ID: "task-started-" + id, Text: text, TS: h.cfg.Now()})
		for _, e := range h.earlyHand[res.Session] {
			h.handoverLocked(t, e.state, e.terminal)
		}
		delete(h.earlyHand, res.Session)
		if e, ok := h.early[res.Session]; ok {
			delete(h.early, res.Session)
			h.turnEndedLocked(t, e.text, e.err)
		}
	}
	h.saveLocked()
	if len(h.asking) == 0 {
		h.early, h.earlyHand = nil, nil
	}
}

// unstartedLocked reports that t never started: to the engine, and to the
// person in the conversation, who otherwise depends on the model to pass it
// on. others are the executors to offer instead. A coding task's failures
// are told by its own card and messages.
func (h *Host) unstartedLocked(t *localTask, reason, why string, others []ExecutorInfo) {
	ev := map[string]any{"kind": "failed", "reason": reason}
	if !t.Brief {
		ev["told"] = true
		text := fmt.Sprintf("任务「%s」没能开始：%s", t.Title, why)
		var names []string
		for _, e := range others {
			// Alcove names the executor that failed as 「its title」.
			if e.ID != t.Executor && !strings.Contains(why, "「"+e.Label+"」") {
				names = append(names, e.Label)
			}
		}
		if len(names) > 0 {
			text += "\n\n可以让我再试一次，或者换一个执行者：" + strings.Join(names, "、") + "。"
		} else if others != nil {
			text += "\n\n可以让我再试一次。"
		}
		h.st.Notices = append(h.st.Notices, notice{ID: "task-failed-" + t.ID, Text: text, TS: h.cfg.Now()})
	}
	h.queueTaskLocked(t, "failed", ev)
}

type idleEvent struct{ text, err string }

type handoverEvent struct{ state, terminal string }

// earlyKeep caps the turn ends held while tasks are being started.
const earlyKeep = 32

// TakesSessionIdle reports whether a task session's turn end may be this
// host's: one of its running tasks has the session, or a task.start is
// under way whose session it does not know yet.
func (h *Host) TakesSessionIdle(sessionID string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.asking) > 0 {
		return true
	}
	for _, t := range h.st.Tasks {
		if t.Session == sessionID && t.State == "running" {
			return true
		}
	}
	return false
}

// SessionIdle is Alcove's onSessionIdle: the task's turn ended.
func (h *Host) SessionIdle(sessionID, text, errText string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	var t *localTask
	for _, x := range h.st.Tasks {
		if x.Session == sessionID && x.State == "running" {
			t = x
		}
	}
	if t == nil {
		// Possibly a task whose start is still being recorded: ask
		// delivers it once it knows the session.
		if len(h.asking) > 0 && len(h.early) < earlyKeep {
			if h.early == nil {
				h.early = map[string]idleEvent{}
			}
			h.early[sessionID] = idleEvent{text, errText}
		}
		return
	}
	h.turnEndedLocked(t, text, errText)
}

// TaskHandover is Alcove's onTaskHandover for a coding task's session
// (state "terminal" or "returned"): the engine pauses the task while the
// user has the session in a terminal. False when no coding task of this
// host has the session.
func (h *Host) TaskHandover(sessionID, state, terminal string) bool {
	if state != "terminal" && state != "returned" {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, t := range h.st.Tasks {
		if t.Session != sessionID || !t.Brief {
			continue
		}
		h.handoverLocked(t, state, terminal)
		h.saveLocked()
		return true
	}
	// Possibly a task whose start is still being recorded: ask delivers it
	// once it knows the session. Not this host's for sure, so false.
	if len(h.asking) > 0 && len(h.earlyHand) < earlyKeep && len(h.earlyHand[sessionID]) < earlyKeep {
		if h.earlyHand == nil {
			h.earlyHand = map[string][]handoverEvent{}
		}
		h.earlyHand[sessionID] = append(h.earlyHand[sessionID], handoverEvent{state, terminal})
	}
	return false
}

// handoverLocked queues a takeover event of a coding task for the engine.
func (h *Host) handoverLocked(t *localTask, state, terminal string) {
	if !t.Brief {
		return
	}
	t.Handovers++
	ev := map[string]any{"kind": "handover", "state": state}
	if terminal != "" {
		ev["terminal"] = terminal
	}
	h.queueTaskLocked(t, fmt.Sprintf("h%d", t.Handovers), ev)
}

func stoppedTurn(reason string) bool {
	return reason == "你停下了这一轮" || strings.HasPrefix(reason, "你停下了这一轮（")
}

// turnEndedLocked reports a task turn's end to the engine.
func (h *Host) turnEndedLocked(t *localTask, text, errText string) {
	t.Turns++
	t.Last = h.cfg.Now()
	if errText != "" {
		t.State = "failed"
		t.Interrupted = stoppedTurn(errText)
		h.queueTaskLocked(t, "failed", map[string]any{"kind": "failed", "reason": clip(errText, 1900)})
	} else {
		if strings.TrimSpace(text) == "" {
			text = "（任务没有给出文字汇报）"
		}
		t.State = "idle"
		ev := map[string]any{"kind": "report", "text": text, "final": true, "state": "ready"}
		if t.Card != "" {
			ev = cardReport(text)
		} else if !t.Brief {
			if question := cardReport(text); question["question"] != nil {
				ev = question
			}
		}
		h.queueTaskLocked(t, fmt.Sprintf("r%d", t.Turns), ev)
	}
	h.activity = h.cfg.Now()
	h.saveLocked()
}

// input is the engine's task.input: a follow-up for a task's session.
func (h *Host) input(ctx context.Context, raw json.RawMessage) (any, error) {
	var q struct {
		TaskID  string `json:"taskId"`
		InputID string `json:"inputId"`
		Text    string `json:"text"`
	}
	if err := json.Unmarshal(raw, &q); err != nil || q.TaskID == "" || q.Text == "" {
		return nil, fmt.Errorf("task.input needs taskId and text")
	}
	// Held until the prompt is queued: a stop meanwhile cancels after it.
	h.taskOp.Lock()
	defer h.taskOp.Unlock()
	h.mu.Lock()
	t := h.st.Tasks[q.TaskID]
	if t != nil && q.InputID != "" && slices.Contains(t.Inputs, q.InputID) {
		h.mu.Unlock()
		return map[string]bool{"delivered": true}, nil
	}
	if t == nil || (t.State != "running" && t.State != "idle") {
		h.mu.Unlock()
		return map[string]bool{"delivered": false}, nil
	}
	// Running before the prompt goes out: its turn may end before
	// PromptTask returns.
	ws, sid, was := t.Workspace, t.Session, t.State
	t.State = "running"
	h.mu.Unlock()
	if err := h.cfg.PromptTask(ctx, ws, sid, q.Text); err != nil {
		h.logf("warn", "local task %s: input: %v", q.TaskID, err)
		h.mu.Lock()
		if t.State == "running" {
			t.State = was
		}
		h.mu.Unlock()
		// An error, not delivered: false, so the engine sends it again.
		return nil, fmt.Errorf("prompting the task's session: %w", err)
	}
	h.mu.Lock()
	if q.InputID != "" {
		t.Inputs = append(t.Inputs, q.InputID)
		if n := len(t.Inputs); n > inputsKeep {
			t.Inputs = t.Inputs[n-inputsKeep:]
		}
	}
	h.saveLocked()
	h.mu.Unlock()
	return map[string]bool{"delivered": true}, nil
}

// stop is the engine's task.stop.
func (h *Host) stop(ctx context.Context, raw json.RawMessage) (any, error) {
	var q struct {
		TaskID string `json:"taskId"`
		Reason string `json:"reason"`
	}
	if err := json.Unmarshal(raw, &q); err != nil || q.TaskID == "" {
		return nil, fmt.Errorf("task.stop needs taskId")
	}
	h.mu.Lock()
	t := h.st.Tasks[q.TaskID]
	if t == nil || (t.finished() && !t.Cancelling) {
		h.mu.Unlock()
		return map[string]bool{"ok": true}, nil
	}
	if !t.finished() {
		t.Cancelling = t.State == "running"
		t.State = "stopped"
		// A split hands the Ticket's work to its children (ADR 0008): the question stays, its answer is the
		// workspace of the whole Ticket tree, and the session it starts is cancelled at once (ask).
		if cancel := h.asking[q.TaskID]; cancel != nil && q.Reason != "split" {
			cancel() // withdraws the question in Alcove
			if h.treeWaiting[q.TaskID] {
				h.wakeTreeLocked()
			}
		}
		h.queueTaskLocked(t, "ended", map[string]any{"kind": "ended", "reason": q.Reason})
		h.saveLocked()
	}
	cancelling := t.Cancelling
	h.mu.Unlock()
	if cancelling {
		h.taskOp.Lock()
		err := h.cancelTurn(ctx, t)
		h.taskOp.Unlock()
		if err != nil {
			h.logf("warn", "local task %s: cancel: %v", q.TaskID, err)
			return nil, fmt.Errorf("cancelling the task's session: %w", err)
		}
	}
	return map[string]bool{"ok": true}, nil
}

// continuePrompt tells an interrupted session to go on. The task material
// goes along, for a session that no longer has its first message.
func continuePrompt(prompt string) string {
	return "上一轮已中断。用户让你接着做：先核对已有进展和工作区里的改动，从中断的地方继续，不要重做已完成的部分。做完照原来的要求汇报。任务材料附在下面，供核对。\n\n" + prompt
}

// workerPrompt is the task session's first message.
func workerPrompt(prompt string, card bool) string {
	ask := "做完后用一段话汇报结果，这段话会原样交回助手；需要决定才能继续时，最后一行写「问用户：<一个问题>」然后停下，助手会先判断能否直接回答。"
	if card {
		ask = "这是看板上的一张卡片。需要回答才能继续时，最后一行写「" + askPrefix + "<一个问题>」然后停下；拿到回答后继续。" +
			"做完后用一段话交付结果，这段话会原样写在卡片上；做不了时直接说明原因。"
	}
	return "你是本次任务的执行者。按派单助手给出的任务要求工作，不要代入其他助手的身份。下面是任务材料（JSON：title 是标题，assignment 是要做的事，trigger 是起因消息，mandate 是权限限制，必须遵守）。\n\n" +
		ask + "需要决定时优先用 ask_user_question 提问并等待回复，只有工具不可用时才用末行提问。答复可能来自主 Bot，仅在原任务范围内有效，不代表用户授予新权限。汇报时只说收到的结论，不得把代答写成用户本人选择或批准。后续收到用户补充时，沿用原任务的范围和权限，先核对已有进展，再处理新增要求，不重复已完成的工作。超出原授权范围或属于其他任务时交回助手，单纯致谢无需再执行。" + "\n\n```json\n" + prompt + "\n```"
}

// botRulesLocked is what a contact bot's worker is told of the bot it works
// for: its persona, and its skills with where they are. Without it the
// worker does the job by its own habits. Index's workers get neither: her
// SOUL is how she talks.
func (h *Host) botRulesLocked() string {
	if !h.cfg.FixedPersona {
		return ""
	}
	var b strings.Builder
	if p := strings.TrimSpace(h.fixedPersona); p != "" {
		b.WriteString("\n\n## 派活的 bot 的设定\n\n你替它干活，做事按它的规矩来。设定不改变你的权限，和上面的任务材料冲突时以任务材料为准。\n\n" + p)
	}
	var skills []Skill
	if h.cfg.SkillsOut != "" {
		var err error
		if skills, err = h.handSkills(); err != nil {
			h.logf("warn", "hand the skills to a worker: %v", err)
			b.WriteString("\n\n它有技能没能交给你，在汇报里写明：" + err.Error())
		}
	}
	var list []string
	for _, s := range skills {
		list = append(list, fmt.Sprintf("- %s：%s\n  `%s`", s.Name, s.Description, filepath.Join(s.Dir, "SKILL.md")))
	}
	if len(list) > 0 {
		b.WriteString("\n\n## 它的技能\n\n动手前先读和这件事有关的技能并照着做；技能里提到的文件在它自己的文件夹里。读不到就在汇报里写明，不要猜内容。\n\n" + strings.Join(list, "\n"))
	}
	return b.String()
}

// askPrefix starts the last line of a card task's turn that asks the person.
const askPrefix = "问用户："

// cardReport is a card task's turn end: a last line asking the person puts
// the question on the card (the Ticket waits); anything else is its answer,
// delivered.
func cardReport(text string) map[string]any {
	lines := strings.Split(strings.TrimRight(text, " \t\r\n"), "\n")
	last := strings.TrimSpace(lines[len(lines)-1])
	for _, p := range []string{askPrefix, "问用户:"} {
		if q, ok := strings.CutPrefix(last, p); ok && strings.TrimSpace(q) != "" {
			return map[string]any{"kind": "report", "text": text, "final": false, "state": "progress", "question": strings.TrimSpace(q)}
		}
	}
	return map[string]any{"kind": "report", "text": text, "final": true, "state": "ready", "deliverable": map[string]any{"kind": "answer", "text": text}}
}

// promptCardLocked is the card a task.launch's prompt was started from
// (its trigger.trigger_id), or "".
func (h *Host) promptCardLocked(prompt string) string {
	var p struct {
		Trigger struct {
			ID string `json:"trigger_id"`
		} `json:"trigger"`
	}
	if json.Unmarshal([]byte(prompt), &p) != nil || !cardLike(p.Trigger.ID) {
		return ""
	}
	return h.st.CardTriggers[p.Trigger.ID]
}

// taskDetail is what the person reads before deciding: the assignment, or
// the message that caused it.
func taskDetail(prompt string) string {
	var p struct {
		Assignment string `json:"assignment"`
		Trigger    struct {
			Text string `json:"text"`
		} `json:"trigger"`
	}
	json.Unmarshal([]byte(prompt), &p)
	switch {
	case p.Assignment != "":
		return clip(p.Assignment, 600)
	case p.Trigger.Text != "":
		return "起因：" + clip(p.Trigger.Text, 600)
	}
	return ""
}

func clip(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

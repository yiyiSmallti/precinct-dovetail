package core

import (
	"context"
	"strings"
	"testing"

	alcove "github.com/yiyiSmallti/precinct-dovetail/sdk/alcove-plugin-go"

	"github.com/yiyiSmallti/precinct-dovetail/plugins/alcove/cloister/internal/cloister"
)

// cardOf waits for the card the daily assistant shows under id.
func cardOf(t *testing.T, h *fakeHost, id string, ok func(*alcove.Card) bool) *alcove.Card {
	t.Helper()
	var got *alcove.Card
	eventually(t, "card "+id, func() bool {
		it, found := h.item(id)
		got = it.Card
		return found && it.Card != nil && ok(it.Card)
	})
	return got
}

func hasAction(c *alcove.Card, id string) bool {
	for _, a := range c.Actions {
		if a.ID == id {
			return true
		}
	}
	return false
}

// knowWS makes ids workspaces Alcove lists, attached to this plugin, once
// the list read at start is in.
func knowWS(t *testing.T, c *Core, h *fakeHost, ids ...string) {
	t.Helper()
	eventually(t, "the workspace list read at start", func() bool { c.mu.Lock(); defer c.mu.Unlock(); return c.known != nil })
	h.mu.Lock()
	c.mu.Lock()
	c.known = map[string]alcove.Workspace{}
	for _, id := range ids {
		w := alcove.Workspace{ID: id, Owner: PluginName}
		h.ws = append(h.ws, w)
		c.known[id] = w
		if ow := c.st.Workspaces[id]; ow != nil {
			ow.Removed = false // the list read at start did not have it
		}
	}
	c.mu.Unlock()
	h.mu.Unlock()
}

func addLocalTask(c *Core, lt *LocalTask) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.st.LocalTasks == nil {
		c.st.LocalTasks = map[string]*LocalTask{}
	}
	c.st.LocalTasks[lt.ID] = lt
}

// A device whose only org folder is a backup folder cannot take the task:
// the card says why and where to set up an org workspace.
func TestLocalTaskCardBackupFolderOnly(t *testing.T) {
	c, _, h, _ := setup(t, Config{})
	c.mu.Lock()
	c.st.Backups = map[string]*OrgWS{"wb": {AlcoveID: "wb", Name: "资料备份"}}
	c.mu.Unlock()
	knowWS(t, c, h, "wb")
	addLocalTask(c, &LocalTask{ID: "asg_b", Title: "整理资料", TicketID: "tkt_b", State: "offered"})
	c.showLocalTask(context.Background(), "asg_b")
	card := cardOf(t, h, localCardPrefix+"asg_b", func(*alcove.Card) bool { return true })
	if !strings.Contains(card.Body, "组织备份文件夹（「资料备份」）") || !strings.Contains(card.Body, "不能接任务") ||
		!strings.Contains(card.Body, "「设置 → 组织 → 组织工作区」") || len(card.Actions) != 1 || !hasAction(card, "decline") {
		t.Fatalf("card: %+v", card)
	}
}

// The title follows what the card offers, and a missing cloud button says
// why.
func TestLocalTaskCardTitleAndCloudButton(t *testing.T) {
	c, _, h, _ := setup(t, Config{})
	c.mu.Lock()
	c.st.Workspaces = map[string]*OrgWS{"w1": {AlcoveID: "w1", CloudID: "ws_1", Name: "资料"}}
	c.mu.Unlock()
	knowWS(t, c, h, "w1")
	addLocalTask(c, &LocalTask{ID: "asg_c", Title: "整理资料", TicketID: "tkt_c", State: "offered"})
	c.showLocalTask(context.Background(), "asg_c")
	card := cardOf(t, h, localCardPrefix+"asg_c", func(*alcove.Card) bool { return true })
	if card.Title != "日常助手想在本机运行：整理资料" || hasAction(card, "cloud:w1") || !hasAction(card, "run:w1") ||
		!strings.Contains(card.Body, "这个组织工作区的写入权现在在别处，不能派到云端") {
		t.Fatalf("held elsewhere: %+v", card)
	}
	c.mu.Lock()
	c.st.Workspaces["w1"].LeaseToken = "lt"
	c.mu.Unlock()
	c.showLocalTask(context.Background(), "asg_c")
	card = cardOf(t, h, localCardPrefix+"asg_c", func(c *alcove.Card) bool { return hasAction(c, "cloud:w1") })
	if card.Title != "日常助手派来一个任务：整理资料" || strings.Contains(card.Body, "写入权") {
		t.Fatalf("holding: %+v", card)
	}
}

// A task running when Alcove restarted is offered again, not failed: the
// old session is cancelled, nothing starts by itself, and a run starts it
// once more in a session of its own whose idle alone ends it.
func TestLocalTaskInterruptedRunsAgain(t *testing.T) {
	c, _, h, _ := setup(t, Config{})
	ctx := context.Background()
	c.mu.Lock()
	c.st.Workspaces = map[string]*OrgWS{"w1": {AlcoveID: "w1", CloudID: "ws_1", Name: "资料", LeaseToken: "lt"}}
	c.mu.Unlock()
	knowWS(t, c, h, "w1")
	addLocalTask(c, &LocalTask{ID: "asg_i", Title: "整理资料", TicketID: "tkt_i", State: "running", Workspace: "w1", AcceptedHere: true})
	c.mu.Lock()
	c.interruptedLocalTasks()
	lt := c.st.LocalTasks["asg_i"]
	if lt.State != "offered" || !lt.Interrupted || len(lt.Outbox) != 1 || lt.Outbox[0]["kind"] != "report" || lt.Outbox[0]["state"] != "blocked" {
		c.mu.Unlock()
		t.Fatalf("after restart: %+v", lt)
	}
	c.mu.Unlock()

	c.refreshLocalCards(ctx)
	h.mu.Lock()
	prompts, cancels := len(h.prompts), append([]string(nil), h.cancels...)
	h.mu.Unlock()
	if prompts != 0 || len(cancels) != 1 || cancels[0] != "w1|task-asg_i" {
		t.Fatalf("refresh: %d prompts, cancels %v", prompts, cancels)
	}
	card := cardOf(t, h, localCardPrefix+"asg_i", func(c *alcove.Card) bool { return hasAction(c, "stop") })
	if !strings.Contains(card.Body, "Alcove 重启时任务中断了，点运行可以重新开始") || !hasAction(card, "run:w1") ||
		hasAction(card, "decline") || hasAction(card, "cloud:w1") {
		t.Fatalf("interrupted card: %+v", card)
	}
	// A replayed acceptance does not start it on its own.
	c.localTask(ctx, &cloister.LocalTask{TaskID: "asg_i", Op: "settled", State: "accepted", DeviceID: c.st.DeviceID})
	h.mu.Lock()
	prompts = len(h.prompts)
	h.mu.Unlock()
	if prompts != 0 {
		t.Fatal("a replayed acceptance started the interrupted task")
	}

	if err := c.localTaskAction(ctx, "asg_i", "run:w1"); err != nil {
		t.Fatal(err)
	}
	h.mu.Lock()
	got := append([]string(nil), h.prompts...)
	h.mu.Unlock()
	if len(got) != 1 || !strings.HasPrefix(got[0], "w1|task-asg_i@1|") {
		t.Fatalf("run again: prompts %v", got)
	}
	// The cancelled session's late idle is not this run's answer.
	c.SessionIdle(alcove.SessionIdle{SessionID: "task-asg_i", Text: "旧的"})
	c.mu.Lock()
	state := lt.State
	c.mu.Unlock()
	if state != "running" {
		t.Fatalf("an idle of the old session ended the new run: %s", state)
	}
	c.SessionIdle(alcove.SessionIdle{SessionID: "task-asg_i@1", Text: "做完了"})
	c.mu.Lock()
	state = lt.State
	c.mu.Unlock()
	if state != "done" {
		t.Fatalf("after the new run's idle: %s", state)
	}
}

// An interrupted task the user does not want any more is stopped from its
// card.
func TestLocalTaskInterruptedStop(t *testing.T) {
	c, _, _, _ := setup(t, Config{})
	addLocalTask(c, &LocalTask{ID: "asg_s", Title: "x", State: "offered", Workspace: "w1", AcceptedHere: true, Interrupted: true, Halted: true})
	if err := c.localTaskAction(context.Background(), "asg_s", "decline"); err == nil {
		t.Fatal("decline on a task accepted here")
	}
	if err := c.localTaskAction(context.Background(), "asg_s", "stop"); err != nil {
		t.Fatal(err)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if lt := c.st.LocalTasks["asg_s"]; lt.State != "done" || lt.Interrupted {
		t.Fatalf("after stop: %+v", lt)
	}
}

// A blocked cloud task says so with its reason and what to do; it moves on
// with the next progress. Approvals name the action in plain words.
func TestCloudTaskCardBlockedApprovalQuestion(t *testing.T) {
	c, _, h, _ := setup(t, Config{})
	ctx := context.Background()
	c.mu.Lock()
	c.st.Tasks = map[string]*CloudTask{"tsk_1": {ID: "tsk_1", Workspace: "w1", Title: "季度报表", State: "running"}}
	c.mu.Unlock()
	id := taskCardPrefix + "tsk_1"

	c.taskEvent(ctx, &cloister.TaskEvent{TaskID: "tsk_1", Seq: 1, Type: "blocked", Summary: "缺少报表模板"})
	card := cardOf(t, h, id, func(c *alcove.Card) bool { return strings.Contains(c.Body, "卡住了") })
	if !strings.Contains(card.Body, "云端任务卡住了：** 缺少报表模板") || !strings.Contains(card.Body, "暂停并拉回本机") || !hasAction(card, "pause") {
		t.Fatalf("blocked: %+v", card)
	}
	c.taskEvent(ctx, &cloister.TaskEvent{TaskID: "tsk_1", Seq: 2, Type: "progress", Summary: "在写"})
	cardOf(t, h, id, func(c *alcove.Card) bool {
		return !strings.Contains(c.Body, "卡住了") && strings.Contains(c.Body, "运行中")
	})

	ev := &cloister.TaskEvent{TaskID: "tsk_1", Seq: 3, Type: "approval_request"}
	ev.Approval = &struct {
		ApprovalID string `json:"approval_id"`
		Action     string `json:"action"`
		Detail     string `json:"detail,omitempty"`
	}{ApprovalID: "apr_1", Action: "git push"}
	c.taskEvent(ctx, ev)
	card = cardOf(t, h, id, func(c *alcove.Card) bool { return hasAction(c, "approve:apr_1") })
	if !strings.Contains(card.Body, "需要你批准：** 把代码推送到远程仓库") {
		t.Fatalf("known approval: %+v", card)
	}
	if what, known := approvalAction("frobnicate_widgets"); known || what != "云端任务要做一个需要你确认的操作" {
		t.Fatalf("unknown action: %q %v", what, known)
	}
	if what, known := approvalAction("发给财务组"); !known || what != "发给财务组" {
		t.Fatalf("chinese action: %q %v", what, known)
	}

	c.mu.Lock()
	c.st.Tasks["tsk_1"].Approval = nil
	c.st.Tasks["tsk_1"].Question = &TaskQuestion{ID: "q1", Prompt: "报表发给谁？"}
	c.mu.Unlock()
	c.showTask(ctx, "tsk_1")
	cardOf(t, h, id, func(c *alcove.Card) bool {
		return strings.Contains(c.Body, "报表发给谁？") && strings.Contains(c.Body, "卡片上没法输入")
	})
}

package main

// Where an organisation Issue's notices show (found 2026-12-18: the receipt
// 「收到新 Issue」, the plan to approve and its outcome of an Issue 阿桂 took
// all went to the person's Index chat, the plan as 「Index · 通知」 under the
// model's English label; the cloud runner's 「方案暂未就绪」 too). Through the
// real sidecar with memberbot_test.go's scripted Alcove, stand-in cloister
// and scripted engines: cloister delivers issue.assigned to the org Index,
// whose engine then sends the Ticket's ticket.changed as the real one does
// after routing, and the person clicks the plan's buttons where they show.
//
// Ways this could pass while the product is wrong, and what rules each out:
//   - the notices still go to the Index chat as well: no inbox.post may
//     carry the bot's Issue, only bots.post to the bot;
//   - the plan names Index or the model's label: its card must name 阿桂
//     and the Issue's own title, word for word;
//   - 待处理 loses the approval, or shows it as the Index's: the task
//     panel's row of the bot's Ticket must keep 开工/退回 with executor
//     bot:gxqt-dev (Alcove names that bot there) and the Issue's title;
//   - the card shows where the click cannot reach: the click on the bot's
//     card must reach the org Index's engine as plan.update and close the
//     card in the bot's conversation, and the row's buttons go with the
//     Ticket's next ticket.changed;
//   - one of the two stays open after the other was clicked: a click on
//     the panel row must close the plan card in the bot's conversation;
//   - the cloud runner's notice about the Issue still goes to the Index
//     chat: with its repository it must show in 阿桂's conversation, and
//     one without (an older cloister, or an Issue with no repository) in
//     the Index chat as before;
//   - a notice moved to another bot leaves a stale receipt behind: the
//     Index chat must show a pointer under the receipt's id;
//   - the organisation's coding bot gets them too, where Alcove neither
//     alerts nor lists what waits: an Issue routed to `code` stays in the
//     Index chat with the panel's buttons;
//   - Alcove cannot tell that several of them are one Issue's, and notifies
//     of one step several times (12-20: five notifications when 阿桂 took an
//     Issue): the receipt, the plan, cloister's messages and the panel row
//     must each name the Issue, the receipt and 已接单 their step as well.
// With ORG_ISSUE_BOT_EVIDENCE set it writes what Alcove was shown there as
// JSON, for e2e/c-org-issue-bot.spec.ts's report.

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	alcove "github.com/yiyiSmallti/precinct-dovetail/sdk/alcove-plugin-go"
)

// notify has the org Index send its host a notification, as an org turn the
// cloister plugin delivers.
func (c *mbCloister) notify(ctx context.Context, id, method string, params any) {
	c.t.Helper()
	trigger := map[string]any{"id": id, "source": "org", "threads": []any{map[string]string{"source": "org", "id": "g-" + id}},
		"actor": map[string]string{"source": "org", "id": "bob"}, "human": true, "at": time.Now().UTC().Format(time.RFC3339), "text": "script " + id,
		"meta": map[string]any{"script": map[string]any{"notify": method, "params": params}}}
	if err := c.conn.Call(ctx, "org.deliver", map[string]any{"trigger": trigger, "turn_id": "turn-" + id}, nil); err != nil {
		c.t.Fatalf("org.deliver %s: %v", id, err)
	}
}

// assign delivers an Issue assigned to the member, as Cloister's bothost
// sends issue.assigned through the cloister plugin.
func (c *mbCloister) assign(ctx context.Context, id, issue, title, repo string) {
	c.t.Helper()
	trigger := map[string]any{"id": id, "source": "org", "threads": []any{map[string]string{"source": "org", "id": "issue:" + issue}},
		"actor": map[string]string{"source": "org", "id": "bob"}, "human": true, "addressed": "direct", "deliverable": "code",
		"at": time.Now().UTC().Format(time.RFC3339), "text": title,
		"meta": map[string]any{"cloisterSource": "project", "kind": "issue.assigned", "project_id": "p1", "issue_id": issue, "generation": 1, "title": title, "repo": repo}}
	if err := c.conn.Call(ctx, "org.deliver", map[string]any{"trigger": trigger, "turn_id": "turn-" + id}, nil); err != nil {
		c.t.Fatalf("org.deliver %s: %v", id, err)
	}
}

// shown is one item as Alcove was asked to show it.
type shown struct {
	Method   string   `json:"method"`
	Bot      string   `json:"bot,omitempty"`
	ID       string   `json:"id"`
	Title    string   `json:"title"`
	Text     string   `json:"text"`
	Executor string   `json:"executor,omitempty"`
	Actions  []string `json:"actions,omitempty"`
	// Issue is the Issue it names: id, title and step.
	Issue alcove.IssueRef `json:"issue"`
}

func (a *mbAlcove) shown() []shown {
	a.mu.Lock()
	defer a.mu.Unlock()
	var out []shown
	for _, p := range a.posts {
		var it struct {
			ID       string `json:"id"`
			Title    string `json:"title"`
			Text     string `json:"text"`
			Executor string `json:"executor"`
			Issue    alcove.IssueRef
			Card     *struct {
				Title   string `json:"title"`
				Body    string `json:"body"`
				Actions []struct {
					Label string `json:"label"`
				} `json:"actions"`
			} `json:"card"`
			Actions []struct {
				Label string `json:"label"`
			} `json:"actions"`
		}
		json.Unmarshal(p.Item, &it)
		s := shown{Method: p.Method, Bot: p.Bot, ID: it.ID, Title: it.Title, Text: it.Text, Executor: it.Executor, Issue: it.Issue}
		for _, b := range it.Actions {
			s.Actions = append(s.Actions, b.Label)
		}
		if it.Card != nil {
			s.Title, s.Text = it.Card.Title, it.Card.Body
			for _, b := range it.Card.Actions {
				s.Actions = append(s.Actions, b.Label)
			}
		}
		out = append(out, s)
	}
	return out
}

// last is the latest item shown by method (and bot) with id, waiting until
// ok takes it.
func (a *mbAlcove) last(t *testing.T, what, method, bot, id string, ok func(shown) bool) shown {
	t.Helper()
	var got shown
	waitUntilT(t, what, func() bool {
		var hit *shown
		for _, s := range a.shown() {
			if s.Method == method && s.Bot == bot && s.ID == id {
				hit = &s
			}
		}
		if hit != nil && ok(*hit) {
			got = *hit
			return true
		}
		return false
	})
	return got
}

func TestOrgIssueNoticesOnBot(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not installed")
	}
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in cloister dials the org link as a Unix socket")
	}
	data := t.TempDir()
	t.Setenv("ALCOVE_DATA_DIR", data)
	t.Setenv("PRECINCT_DAILY_IDLE_AFTER", "1m")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	orgCodeDir, aguiDir := filepath.Join(data, OrgBotDir, "bots", "code"), filepath.Join(data, "bots", "gxqt-dev")
	for _, d := range []string{orgCodeDir, aguiDir} {
		os.MkdirAll(d, 0o700)
	}
	a := &mbAlcove{t: t, ctx: ctx, bots: []alcove.BotInfo{
		{ID: "org:code", Name: "编码", Source: "org", Org: true, Coding: true, Dir: orgCodeDir, Persona: "编码"},
		{ID: "gxqt-dev", Name: "阿桂", Source: "self", Dir: aguiDir, Persona: "你是阿桂。", Tools: []string{"web_search", "card_*"},
			Executors: []string{"claude-code"}, OrgIssueRepos: []string{"gxqt*"}},
	}}
	stop := a.start()
	defer stop()
	c := dialCloister(t, ctx, data, map[string]string{})
	orgDir := filepath.Join(data, OrgBotDir)
	// The org Index's engine starts with a turn that changes nothing; once its executors carry 阿桂, the sidecar has Alcove's
	// list, as it has long before an Issue comes on a device in use.
	c.script(ctx, "s0", "schedule.cancel", map[string]any{"id": "nothing"})
	waitUntilT(t, "阿桂 among the org Index's executors", func() bool { l, _ := executors(orgDir); return strings.Contains(l, "bot:gxqt-dev") })
	now := func() string { return time.Now().UTC().Format(time.RFC3339Nano) }
	evidence := map[string]any{}

	// 1. A code Issue of 阿桂's repository: the receipt is 阿桂's, before any plan.
	const title = "修复导航栏在窄屏下不能折叠的问题"
	c.assign(ctx, "iss-1", "i1", title, "acme/gxqt-web")
	item := "org-issue-plan-iss-1"
	receipt := a.last(t, "the receipt in 阿桂's conversation", "bots.post", "gxqt-dev", item, func(shown) bool { return true })
	if receipt.Title != "组织 · 收到新 Issue" || !strings.Contains(receipt.Text, "「"+title+"」交给了阿桂") {
		t.Fatalf("receipt: %+v", receipt)
	}
	if receipt.Issue != (alcove.IssueRef{ID: "i1", Title: title, Step: alcove.IssueReceived}) {
		t.Fatalf("the receipt names %+v", receipt.Issue)
	}
	evidence["receipt"] = receipt

	// 2. The org Index routed it to 阿桂 (the ticket keeps the Issue's title): the plan is 阿桂's to show.
	plan := "1. 窄屏下导航栏改为可折叠\n2. 跑 e2e 验证\n\n执行者：阿桂（bot:gxqt-dev，接仓库 gxqt* 的代码 Issue）"
	c.notify(ctx, "n1", "ticket.changed", map[string]any{"ticket": map[string]any{"id": "tk-1", "title": title, "state": "awaiting_start",
		"executor": "bot:gxqt-dev", "trigger": "iss-1", "startPlan": plan, "at": now()}})
	review := a.last(t, "the plan in 阿桂's conversation", "bots.post", "gxqt-dev", item, func(s shown) bool { return len(s.Actions) > 0 })
	if review.Title != "组织 · 阿桂 · Issue 方案待审核" || !strings.HasPrefix(review.Text, "阿桂接手的 Issue「"+title+"」，开工后是阿桂看板上的同名卡片。") ||
		!strings.Contains(review.Text, plan) || strings.Join(review.Actions, "/") != "通过并开工/退回待分派" {
		t.Fatalf("plan card: %+v", review)
	}
	evidence["plan"] = review
	row := a.last(t, "tk-1's panel row", "tasks.upsert", "", "tk-1", func(shown) bool { return true })
	if strings.Join(row.Actions, "/") != "开工/退回" || row.Executor != "bot:gxqt-dev" || row.Title != title {
		t.Fatalf("tk-1's panel row is not 阿桂's approval: %+v", row)
	}
	if want := (alcove.IssueRef{ID: "i1", Title: title}); review.Issue != want || row.Issue != want {
		t.Fatalf("the plan names %+v, its panel row %+v", review.Issue, row.Issue)
	}
	evidence["panelRow"] = row

	// 3. The person approves it in 阿桂's conversation: the org Index's engine starts the Ticket.
	if err := a.conn.Call(ctx, "onUiAction", alcove.UIAction{ContributionID: item, Action: "start"}, nil); err != nil {
		t.Fatalf("the click on 阿桂's plan card: %v", err)
	}
	started := find(t, "plan.update tk-1", orgDir, func(e engineEvent) bool {
		return e.Event == "plan.update" && strings.Contains(string(e.Params), `"id":"tk-1"`) && strings.Contains(string(e.Params), `"kind":"start"`)
	})
	evidence["click"] = json.RawMessage(started.Params)
	done := a.last(t, "the approved plan in 阿桂's conversation", "bots.post", "gxqt-dev", item, func(s shown) bool { return len(s.Actions) == 0 && s.Title != review.Title })
	if !strings.HasPrefix(done.Title, "组织 · 阿桂 · Issue 方案已通过") {
		t.Fatalf("after the click: %+v", done)
	}
	evidence["approved"] = done
	// The engine's next ticket.changed for the started Ticket takes the row's buttons.
	c.notify(ctx, "n1b", "ticket.changed", map[string]any{"ticket": map[string]any{"id": "tk-1", "title": title, "state": "queued",
		"executor": "bot:gxqt-dev", "trigger": "iss-1", "at": now()}})
	evidence["rowAfter"] = a.last(t, "tk-1's row without buttons", "tasks.upsert", "", "tk-1", func(s shown) bool { return len(s.Actions) == 0 })

	// 3b. The other way round: 退回 on the panel row of another of 阿桂's Issues closes its plan card in 阿桂's conversation.
	c.assign(ctx, "iss-4", "i4", "管理后台加暗色主题", "acme/gxqt-admin")
	c.notify(ctx, "n4", "ticket.changed", map[string]any{"ticket": map[string]any{"id": "tk-4", "title": "管理后台加暗色主题", "state": "awaiting_start",
		"executor": "bot:gxqt-dev", "trigger": "iss-4", "startPlan": "1. 加主题\n2. 截图对比", "at": now()}})
	open := a.last(t, "iss-4's plan in 阿桂's conversation", "bots.post", "gxqt-dev", "org-issue-plan-iss-4", func(s shown) bool { return len(s.Actions) > 0 })
	a.last(t, "tk-4's panel row with buttons", "tasks.upsert", "", "tk-4", func(s shown) bool { return len(s.Actions) > 0 })
	var edit alcove.TaskEditResult
	if err := a.conn.Call(ctx, "onTaskEdit", map[string]any{"id": "tk-4", "change": map[string]any{"action": "return"}}, &edit); err != nil || !edit.Accepted {
		t.Fatalf("退回 on tk-4's panel row: %+v %v", edit, err)
	}
	returned := find(t, "plan.update tk-4", orgDir, func(e engineEvent) bool {
		return e.Event == "plan.update" && strings.Contains(string(e.Params), `"id":"tk-4"`) && strings.Contains(string(e.Params), `"kind":"return"`)
	})
	settled := a.last(t, "iss-4's plan card closed", "bots.post", "gxqt-dev", "org-issue-plan-iss-4", func(s shown) bool { return len(s.Actions) == 0 && s.Title != open.Title })
	if settled.Title != "组织 · 阿桂 · Issue 已退回或取消" {
		t.Fatalf("after 退回 on the panel: %+v", settled)
	}
	evidence["panelClick"], evidence["panelSettled"] = json.RawMessage(returned.Params), settled

	// 4. An Issue of another repository is the Index's until it routes it, and stays so routed to the organisation's
	// coding bot: plan in the Index chat, buttons on the panel.
	c.assign(ctx, "iss-2", "i2", "整理接口文档", "acme/app")
	a.last(t, "iss-2's receipt in the Index chat", "inbox.post", "", "org-issue-plan-iss-2", func(s shown) bool { return s.Title == "组织 · 收到新 Issue" })
	c.notify(ctx, "n2", "ticket.changed", map[string]any{"ticket": map[string]any{"id": "tk-2", "title": "整理接口文档", "state": "awaiting_start",
		"executor": "code", "trigger": "iss-2", "startPlan": "1. 整理\n2. 校对", "at": now()}})
	indexPlan := a.last(t, "iss-2's plan in the Index chat", "inbox.post", "", "org-issue-plan-iss-2", func(s shown) bool { return len(s.Actions) > 0 })
	indexRow := a.last(t, "tk-2's panel row", "tasks.upsert", "", "tk-2", func(shown) bool { return true })
	if indexPlan.Title != "组织 · Issue 方案待审核" || strings.Join(indexRow.Actions, "/") != "开工/退回" {
		t.Fatalf("the org coding bot's Issue: plan %+v, row %+v", indexPlan, indexRow)
	}
	for _, s := range a.shown() {
		if s.Method == "bots.post" && s.Bot == "org:code" {
			t.Fatalf("an Issue's notice in org:code's conversation: %+v", s)
		}
	}
	evidence["indexPlan"], evidence["indexRow"] = indexPlan, indexRow

	// 5. One whose receipt no member's bot took (Alcove's list came after it, say) and that the plan gives 阿桂: the
	// plan goes to 阿桂, and the receipt in the Index chat becomes a pointer there.
	c.assign(ctx, "iss-3", "i3", "首页加载慢", "acme/web")
	a.last(t, "iss-3's receipt in the Index chat", "inbox.post", "", "org-issue-plan-iss-3", func(s shown) bool { return s.Title == "组织 · 收到新 Issue" })
	c.notify(ctx, "n3", "ticket.changed", map[string]any{"ticket": map[string]any{"id": "tk-3", "title": "首页加载慢", "state": "awaiting_start",
		"executor": "bot:gxqt-dev", "trigger": "iss-3", "startPlan": "1. 查\n2. 改", "at": now()}})
	moved := a.last(t, "iss-3's plan in 阿桂's conversation", "bots.post", "gxqt-dev", "org-issue-plan-iss-3", func(s shown) bool { return len(s.Actions) > 0 })
	pointer := a.last(t, "the pointer in the Index chat", "inbox.post", "", "org-issue-plan-iss-3", func(s shown) bool { return s.Title == "组织 · Issue 已转交" })
	if moved.Title != "组织 · 阿桂 · Issue 方案待审核" || pointer.Text != "Issue「首页加载慢」的方案和进展改在阿桂的对话里。" {
		t.Fatalf("moved plan %+v, pointer %+v", moved, pointer)
	}
	evidence["movedPlan"], evidence["pointer"] = moved, pointer

	// 6. The cloud runner's 「方案暂未就绪」, as cloister passes on its meta (core.showMessage): with the repository it is
	// 阿桂's; without one it stays in the Index chat.
	retry := func(id, text string, issue map[string]string) {
		params := map[string]any{"item": map[string]any{"id": id, "kind": "message", "text": text, "ts": now()}}
		if issue != nil {
			params["issue"] = issue
		}
		if err := c.conn.Call(ctx, "org.notify", params, nil); err != nil {
			t.Fatalf("org.notify %s: %v", id, err)
		}
	}
	// Index's 已接单 in the Index chat: its Issue and step come through.
	retry("msg-ack_iss-2", "已接单：整理接口文档。", map[string]string{"id": "i2", "step": alcove.IssueAccepted})
	ack := a.last(t, "the acknowledgement in the Index chat", "inbox.post", "", "org-msg-ack_iss-2", func(shown) bool { return true })
	if ack.Issue != (alcove.IssueRef{ID: "i2", Step: alcove.IssueAccepted}) {
		t.Fatalf("the acknowledgement names %+v", ack.Issue)
	}
	retry("msg-retry_iss-1", "Issue「"+title+"」的方案暂未就绪，云端稍后自动重试。", map[string]string{"id": "i1", "repo": "acme/gxqt-web"})
	retry("msg-retry_iss-2", "Issue「整理接口文档」的方案暂未就绪，云端稍后自动重试。", map[string]string{"id": "i2"})
	evidence["retry"] = a.last(t, "the retry notice in 阿桂's conversation", "bots.post", "gxqt-dev", "org-msg-retry_iss-1", func(shown) bool { return true })
	evidence["retryIndex"] = a.last(t, "the repository-less retry notice in the Index chat", "inbox.post", "", "org-msg-retry_iss-2", func(shown) bool { return true })

	// Nothing of 阿桂's Issue reached the Index chat.
	var leaked []shown
	for _, s := range a.shown() {
		if s.Method == "inbox.post" && (s.ID == item || strings.Contains(s.Text, title)) {
			leaked = append(leaked, s)
		}
	}
	if len(leaked) > 0 {
		t.Fatalf("阿桂's Issue in the Index chat: %+v", leaked)
	}
	if path := os.Getenv("ORG_ISSUE_BOT_EVIDENCE"); path != "" {
		evidence["shown"] = a.shown()
		b, _ := json.MarshalIndent(evidence, "", "  ")
		if err := os.WriteFile(path, b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

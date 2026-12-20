package host

import (
	"context"
	"time"
)

func issueItemID(trigger string) string { return "issue-plan-" + trigger }

// A receipt, review and resolution share one inbox ID. Only a locally delivered
// assignment owns a receipt. Replayed tickets cannot revive a wiped card.
func (h *Host) issuePlan(t TicketChanged) {
	id := issueItemID(t.Trigger)
	if t.State != "awaiting_start" {
		h.finishIssuePlan(id, t.ID, t.State == "cancelled")
		return
	}
	h.issueOp.Lock()
	defer h.issueOp.Unlock()
	h.mu.Lock()
	old := h.st.OrgItems[id]
	if old == nil || !old.Cleared.IsZero() || old.PlanTicket != "" || !h.firingLocked() {
		h.mu.Unlock()
		return
	}
	// The Issue's own title, as the receipt kept it: the ticket's may be the
	// model's label on a receipt from before the engine kept it.
	title := old.Issue
	if title == "" {
		title = t.Title
	}
	it := &orgItem{At: old.At, PlanTicket: t.ID, Issue: title, IssueID: old.IssueID, Title: "Issue 方案待审核", Text: "「" + title + "」\n\n" + t.StartPlan + "\n\n如需调整，请在连廊的 Issue 详情提交修改意见。",
		Actions: []Button{{ID: "start", Label: "通过并开工", Style: "primary"}, {ID: "return", Label: "退回待分派", Style: "danger"}}}
	// The bot the plan gives the Issue to reviews it with the person in
	// its own conversation, named with the card it will work on.
	if owner, ok := h.issueOwner(t.Executor, ""); ok {
		it.Bot, it.BotName = owner.ID, owner.Name
		it.Title = owner.Name + " · Issue 方案待审核"
		it.Text = owner.Name + "接手的 Issue「" + title + "」，开工后是" + owner.Name + "看板上的同名卡片。\n\n" + t.StartPlan + "\n\n如需调整，请在连廊的 Issue 详情提交修改意见。"
	}
	h.replaceIssueLocked(id, old, it)
}

// settleIssuePlan closes the plan card of ticket's Issue once its start
// or return was applied, wherever it was clicked.
func (h *Host) settleIssuePlan(ticket string, returned bool) {
	h.mu.Lock()
	id := ""
	for k, it := range h.st.OrgItems {
		if it.PlanTicket == ticket {
			id = k
		}
	}
	h.mu.Unlock()
	if id != "" {
		h.finishIssuePlan(id, ticket, returned)
	}
}

func (h *Host) finishIssuePlan(id, ticket string, returned bool) {
	h.issueOp.Lock()
	defer h.issueOp.Unlock()
	h.mu.Lock()
	old := h.st.OrgItems[id]
	if old == nil || old.PlanTicket != ticket || len(old.Actions) == 0 {
		h.mu.Unlock()
		return
	}
	it := *old
	it.Actions = nil
	it.Title = "Issue 方案已通过"
	if returned {
		it.Title = "Issue 已退回或取消"
	}
	if it.BotName != "" {
		it.Title = it.BotName + " · " + it.Title
	}
	h.replaceIssueLocked(id, old, &it)
}

// Called with issueOp and mu held. Release mu before contacting Alcove.
func (h *Host) replaceIssueLocked(id string, old, it *orgItem) {
	h.st.OrgItems[id] = it
	if err := h.saveLocked(); err != nil {
		h.st.OrgItems[id] = old
		h.mu.Unlock()
		h.logf("warn", "saving Issue plan: %v", err)
		return
	}
	h.mu.Unlock()
	h.postIssue(id, it, old.Bot)
}

// postIssue shows an Issue's item where it belongs. One that moved (the
// plan went to another bot than the receipt's) leaves a pointer where it
// was, under the same id, so no stale receipt stays there.
func (h *Host) postIssue(id string, it *orgItem, was string) {
	ctx, cancel := context.WithTimeout(h.ctx, 15*time.Second)
	defer cancel()
	if err := h.postOrg(ctx, it.Bot, orgItemView(id, it)); err != nil {
		h.logf("warn", "posting Issue plan: %v", err)
	}
	if was == it.Bot {
		return
	}
	where := "Index 的对话"
	if it.BotName != "" {
		where = it.BotName + "的对话"
	}
	moved := &orgItem{Title: "Issue 已转交", Text: "Issue「" + it.Issue + "」的方案和进展改在" + where + "里。", At: it.At}
	if err := h.postOrg(ctx, was, orgItemView(id, moved)); err != nil {
		h.logf("warn", "posting Issue pointer: %v", err)
	}
}

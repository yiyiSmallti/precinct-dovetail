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
	it := &orgItem{At: old.At, PlanTicket: t.ID, Title: "Issue 方案待审核", Text: "「" + t.Title + "」\n\n" + t.StartPlan + "\n\n如需调整，请在连廊的 Issue 详情提交修改意见。",
		Actions: []Button{{ID: "start", Label: "通过并开工", Style: "primary"}, {ID: "return", Label: "退回待分派", Style: "danger"}}}
	h.replaceIssueLocked(id, old, it)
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
	h.postIssue(id, it)
}

func (h *Host) postIssue(id string, it *orgItem) {
	ctx, cancel := context.WithTimeout(h.ctx, 15*time.Second)
	defer cancel()
	if err := h.cfg.Post(ctx, orgItemView(id, it)); err != nil {
		h.logf("warn", "posting Issue plan: %v", err)
	}
}

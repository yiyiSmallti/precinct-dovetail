package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/yiyiSmallti/precinct-dovetail/sdk/alcove-plugin-go/jsonrpc"
)

// The org bot does not talk to the person directly: what cloister has them
// see (bot messages, task cards, local task requests, wipes) comes over the
// org link as org.notify and shows here, in this conversation, marked as
// from the organization. A click on one of its buttons goes back to
// cloister as org.action; a wipe clears them all at once (org.clear).

// orgItemPrefix starts the conversation item id of an org item.
const orgItemPrefix = "org-"

// orgItem is one item cloister had shown, by cloister's item id.
type orgItem struct {
	PlanTicket string    `json:"planTicket,omitempty"` // local Issue review, handled by plan.update
	Title      string    `json:"title,omitempty"`
	Text       string    `json:"text"`
	Actions    []Button  `json:"actions,omitempty"`
	Answered   string    `json:"answered,omitempty"` // the label clicked
	At         time.Time `json:"at"`
	// Cleared is when org.clear scrubbed it; the id goes keep after that.
	Cleared time.Time `json:"cleared,omitempty"`
	// Bot is the bot whose conversation shows it, one taking the Issue it
	// is about (Config.IssueOwner); "" is this conversation. BotName is
	// what the person calls that bot, Issue the Issue's own title.
	Bot     string `json:"bot,omitempty"`
	BotName string `json:"botName,omitempty"`
	Issue   string `json:"issue,omitempty"`
	// IssueID is that Issue's id and Step the step of it the item tells,
	// so Alcove notifies the person of a step once (alcove.IssueRef).
	IssueID string `json:"issueId,omitempty"`
	Step    string `json:"step,omitempty"`
}

// IssueOwner is the bot taking an organisation Issue: its id and the name
// the person calls it.
type IssueOwner struct{ ID, Name string }

// issueOwner is Config.IssueOwner while the host can post to a bot's
// conversation.
func (h *Host) issueOwner(executor, repo string) (IssueOwner, bool) {
	if h.cfg.IssueOwner == nil || h.cfg.PostBot == nil {
		return IssueOwner{}, false
	}
	return h.cfg.IssueOwner(executor, repo)
}

// postOrg shows an org item in the conversation of the bot it belongs to,
// or in this one.
func (h *Host) postOrg(ctx context.Context, bot string, it Item) error {
	if bot != "" {
		return h.cfg.PostBot(ctx, bot, it)
	}
	return h.cfg.Post(ctx, it)
}

// orgNotify stores and shows an org.notify item; the same id replaces it.
// It answers only once the item is stored and shown, so cloister keeps it
// until then. One about an Issue of a member's bot's repository shows in
// that bot's conversation, as the Issue's receipt and plan do (the cloud
// runner's 「方案暂未就绪」 went to the Index chat while the rest was the
// bot's, 12-18).
func (h *Host) orgNotify(ctx context.Context, raw json.RawMessage) (any, error) {
	var q struct {
		Issue *struct {
			ID   string `json:"id"`
			Repo string `json:"repo"`
			Step string `json:"step"`
		} `json:"issue"`
		Item struct {
			ID   string `json:"id"`
			Text string `json:"text"`
			TS   string `json:"ts"`
			Card *struct {
				Title   string `json:"title"`
				Body    string `json:"body"`
				Actions []struct {
					ID    string `json:"id"`
					Label string `json:"label"`
					Style string `json:"style"`
				} `json:"actions"`
			} `json:"card"`
		} `json:"item"`
	}
	if err := json.Unmarshal(raw, &q); err != nil || q.Item.ID == "" {
		return nil, jsonrpc.Errorf(jsonrpc.CodeInvalidParams, "org.notify needs item.id")
	}
	it := &orgItem{Text: q.Item.Text, At: h.cfg.Now()}
	if t, err := time.Parse(time.RFC3339Nano, q.Item.TS); err == nil {
		it.At = t
	}
	if c := q.Item.Card; c != nil {
		it.Title, it.Text = c.Title, c.Body
		for _, a := range c.Actions {
			it.Actions = append(it.Actions, Button{ID: a.ID, Label: a.Label, Style: a.Style})
		}
	}
	if q.Issue != nil {
		it.IssueID, it.Step = q.Issue.ID, q.Issue.Step
		if q.Issue.Repo != "" {
			if owner, ok := h.issueOwner("", q.Issue.Repo); ok {
				it.Bot, it.BotName = owner.ID, owner.Name
			}
		}
	}
	h.mu.Lock()
	if h.st.OrgItems == nil {
		h.st.OrgItems = map[string]*orgItem{}
	}
	prev := h.st.OrgItems[q.Item.ID]
	h.st.OrgItems[q.Item.ID] = it
	if err := h.saveLocked(); err != nil {
		if prev != nil {
			h.st.OrgItems[q.Item.ID] = prev
		} else {
			delete(h.st.OrgItems, q.Item.ID)
		}
		h.mu.Unlock()
		return nil, jsonrpc.Errorf(CodeRetryLater, "storing the org item: %v", err)
	}
	h.mu.Unlock()
	if err := h.postOrg(ctx, it.Bot, orgItemView(q.Item.ID, it)); err != nil {
		return nil, jsonrpc.Errorf(CodeRetryLater, "conversation view unavailable: %v", err)
	}
	return map[string]bool{"ok": true}, nil
}

// orgItemView is how an org item shows: a card titled 组织, its buttons
// gone once one was clicked.
func orgItemView(id string, o *orgItem) Item {
	it := Item{ID: orgItemPrefix + id, Title: "组织", Text: o.Text, TS: o.At}
	if o.Title != "" {
		it.Title += " · " + o.Title
	}
	if o.IssueID != "" {
		it.Issue = &Issue{ID: o.IssueID, Title: o.Issue, Step: o.Step}
	}
	if o.Answered != "" {
		it.Text += "\n\n已选择：" + o.Answered
	} else {
		it.Actions = o.Actions
	}
	return it
}

// orgAction hands a click on an org item's button to cloister. The buttons
// go once cloister took it, unless cloister replaced the item meanwhile.
func (h *Host) orgAction(id, actionID string) error {
	h.mu.Lock()
	it, o := h.st.OrgItems[id], h.org
	if it == nil {
		h.mu.Unlock()
		return fmt.Errorf("no card %q", orgItemPrefix+id)
	}
	if it.Answered != "" {
		h.mu.Unlock()
		return nil
	}
	label := ""
	for _, a := range it.Actions {
		if a.ID == actionID {
			label = a.Label
		}
	}
	active := h.projectLinkActiveLocked() && h.firingLocked()
	h.mu.Unlock()
	if label == "" {
		return fmt.Errorf("card %q has no action %q", orgItemPrefix+id, actionID)
	}
	if it.PlanTicket != "" {
		if !active {
			return errors.New("请在当前负责接单的设备上审核方案")
		}
		// PanelEdit closes this card's buttons, and the panel row's go with
		// the Ticket's ticket.changed.
		if ok, reason := h.PanelEdit(it.PlanTicket, map[string]any{"action": actionID}); !ok {
			return fmt.Errorf("方案审核未生效：%s", reason)
		}
		return nil
	}
	if o == nil {
		return errors.New("组织插件没有连上，稍后再试")
	}
	ctx, cancel := context.WithTimeout(h.ctx, 30*time.Second)
	defer cancel()
	if err := o.conn.Call(ctx, "org.action", map[string]string{"id": id, "action": actionID}, nil); err != nil {
		return fmt.Errorf("组织插件没有处理这个操作：%w", err)
	}
	h.mu.Lock()
	if h.st.OrgItems[id] != it {
		h.mu.Unlock()
		return nil
	}
	it.Answered = label
	h.saveLocked()
	view, bot := orgItemView(id, it), it.Bot
	h.mu.Unlock()
	go func() {
		if err := h.postOrg(h.ctx, bot, view); err != nil {
			h.logf("warn", "updating org item %s: %v", id, err)
		}
	}()
	return nil
}

// orgCleared is what an org item says once cloister wiped the org data.
const orgCleared = "（组织消息，已随组织数据清除）"

// orgClear is org.clear: cloister wiped the org data, so every org item
// shown here, but those whose id starts with keep_prefix (its own wipe
// notices), loses its content and buttons. Answered once stored and shown,
// so cloister sends it again otherwise; items cleared by an earlier try are
// shown again too, since their view may not have been updated.
func (h *Host) orgClear(ctx context.Context, raw json.RawMessage) (any, error) {
	h.issueOp.Lock()
	defer h.issueOp.Unlock()
	var q struct {
		KeepPrefix string `json:"keep_prefix"`
	}
	json.Unmarshal(raw, &q)
	h.mu.Lock()
	h.route = newID() // the organisation is gone: the engine's route may be its gateway
	now := h.cfg.Now()
	type shown struct {
		bot string
		it  Item
	}
	var views []shown
	for id, o := range h.st.OrgItems {
		if q.KeepPrefix != "" && strings.HasPrefix(id, q.KeepPrefix) {
			continue
		}
		// It keeps its place: the bot's conversation shows it there.
		c := &orgItem{Text: orgCleared, At: o.At, Cleared: now, Bot: o.Bot}
		h.st.OrgItems[id] = c
		views = append(views, shown{o.Bot, orgItemView(id, c)})
	}
	h.wipeOrgLocked()
	if err := h.saveLocked(); err != nil {
		h.mu.Unlock()
		return nil, jsonrpc.Errorf(CodeRetryLater, "storing the cleared org items: %v", err)
	}
	h.mu.Unlock()
	for _, v := range views {
		if err := h.postOrg(ctx, v.bot, v.it); err != nil {
			return nil, jsonrpc.Errorf(CodeRetryLater, "conversation view unavailable: %v", err)
		}
	}
	return map[string]bool{"ok": true}, nil
}

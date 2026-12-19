package alcoveplugin

import (
	"context"
	"encoding/json"
	"errors"
)

// The bots capability (ADR 0012): bots are contacts the host keeps, each a
// folder with its own SOUL and memory, and the board's cards are work handed
// to one of them. The plugin runs the brains of the bots that live on this
// device; the host owns the contact list and the cards.

// BotInfo is one bot whose home is this device, as bots.list and
// onBotsChanged give it. Dir is the bot's folder (the engine's working
// directory); Persona is the SOUL with the host's baseline already appended,
// used as it is.
type BotInfo struct {
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Signature string          `json:"signature,omitempty"`
	Source    string          `json:"source,omitempty"` // first-party | org | self | imported
	Home      string          `json:"home,omitempty"`
	Dir       string          `json:"dir"`
	Persona   string          `json:"persona"`
	Triggers  json.RawMessage `json:"triggers,omitempty"`
	// Tools is the bot's tools whitelist (bot.json tools).
	Tools []string `json:"tools,omitempty"`
	// Org marks the organisation's bots (ADR 0012 design 8): id org:<id>,
	// the folder under bot-org/bots/, run as the organisation's.
	Org bool `json:"org,omitempty"`
	// Coding marks the coding bot (编码, or its organisation instance):
	// its cards become coding tasks whose worktree is on the device of the
	// card's workspace.
	Coding      bool           `json:"coding,omitempty"`
	Permissions BotPermissions `json:"permissions"`
	// Executors is the bot's hands.executors: the runtime kinds its tasks
	// may run on, matched exactly ("codex" and "codex-native" are two).
	// Empty, or from an Alcove that sends none: every ready runtime.
	Executors []string `json:"executors,omitempty"`
	// OrgIssueRepos is the bot's bot.json orgIssues.repos while the
	// organisation's policy lets a member's own bot (source self or
	// imported, home this device) take its code Issues
	// (alcove_bots.member_bots_take_code_issues); empty otherwise. Patterns
	// are Go path.Match: one without "/" matches the repository's name, one
	// with "/" its owner/name.
	OrgIssueRepos []string `json:"orgIssueRepos,omitempty"`
}

// BotPermissions caps what a bot may do; Assign lists the bots it may
// propose cards to.
type BotPermissions struct {
	Assign []string `json:"assign"`
}

// BotsList returns the bots whose home is this device; Index is not one
// (bots capability).
func (h *Host) BotsList(ctx context.Context) ([]BotInfo, error) {
	var out struct {
		Bots []BotInfo `json:"bots"`
	}
	err := h.call(ctx, "bots.list", struct{}{}, &out)
	return out.Bots, err
}

// BotsPost shows or updates an item in the conversation between the person
// and a bot, as InboxPost does for Index's (bots capability).
func (h *Host) BotsPost(ctx context.Context, bot string, item InboxItem) error {
	return h.call(ctx, "bots.post", map[string]any{"bot": bot, "item": item}, nil)
}

// BotsMake is one step of the first-party 造 bot (ADR 0012 design 7): the
// engine's bot.make for bot, passed through; the host keeps the drafts.
func (h *Host) BotsMake(ctx context.Context, bot string, params json.RawMessage) (json.RawMessage, error) {
	var q map[string]any
	if err := json.Unmarshal(params, &q); err != nil {
		return nil, err
	}
	if q == nil {
		return nil, errors.New("bot.make needs an object of parameters")
	}
	q["bot"] = bot
	var out json.RawMessage
	err := h.call(ctx, "bots.make", q, &out)
	return out, err
}

// BoardCard is one card of the host's board. State is one of the task
// panel's nine; Origin is me, index, bot:<id>, schedule or plugin:<name>.
type BoardCard struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	Body        string `json:"body,omitempty"`
	Assignee    string `json:"assignee"`
	Origin      string `json:"origin,omitempty"`
	State       string `json:"state"`
	ParentID    string `json:"parentId,omitempty"`
	Depth       int    `json:"depth,omitempty"`
	WorkspaceID string `json:"workspaceId,omitempty"`
	Worktree    string `json:"worktree,omitempty"`
	Device      string `json:"device,omitempty"`
	Order       int    `json:"order,omitempty"`
	Due         string `json:"due,omitempty"`
	Question    string `json:"question,omitempty"`
	// Project names the organisation Issue a coding card of the coding
	// bot's organisation instance runs (Charter ADR 0011 C5).
	Project     *CodeDeliveryProject `json:"project,omitempty"`
	Deliverable *PanelDeliverable    `json:"deliverable,omitempty"`
}

// CardDraft is what cards.create takes.
type CardDraft struct {
	Title       string `json:"title"`
	Body        string `json:"body,omitempty"`
	Assignee    string `json:"assignee"`
	ParentID    string `json:"parentId,omitempty"`
	WorkspaceID string `json:"workspaceId,omitempty"`
	Due         string `json:"due,omitempty"`
	// Project, for a card the organisation's Index ("org:index") hands to
	// the coding bot's organisation instance: the Issue it runs. Alcove
	// places it in the organisation workspace holding the Issue's repository.
	Project *CodeDeliveryProject `json:"project,omitempty"`
}

// CardsCreate puts a card on the board for by ("index" or "bot:<id>" of a
// bot living here). A card the board's rules refuse (depth, assign) comes
// back as a JSON-RPC error -32602 whose message says why (bots capability).
func (h *Host) CardsCreate(ctx context.Context, by string, card CardDraft) (BoardCard, error) {
	var out struct {
		Card BoardCard `json:"card"`
	}
	err := h.call(ctx, "cards.create", map[string]any{"by": by, "card": card}, &out)
	return out.Card, err
}

// CardUpdate changes a card whose assignee lives here. Nil fields are left
// as they are; an empty Question clears the card's open question.
type CardUpdate struct {
	ID          string            `json:"id"`
	State       string            `json:"state,omitempty"`
	Question    *string           `json:"question,omitempty"`
	Deliverable *PanelDeliverable `json:"deliverable,omitempty"`
	Note        string            `json:"note,omitempty"`
	// Review, with the waiting state, marks an organisation's Issue card
	// waiting on the organisation's review, not on its owner; false clears it.
	Review *bool `json:"review,omitempty"`
}

// CardsUpdate applies u and returns the card as it is now (bots
// capability).
func (h *Host) CardsUpdate(ctx context.Context, u CardUpdate) (BoardCard, error) {
	var out struct {
		Card BoardCard `json:"card"`
	}
	err := h.call(ctx, "cards.update", u, &out)
	return out.Card, err
}

// CardsList returns the board's cards, only assignee's when it is set
// (bots capability).
func (h *Host) CardsList(ctx context.Context, assignee string) ([]BoardCard, error) {
	params := map[string]any{}
	if assignee != "" {
		params["assignee"] = assignee
	}
	var out struct {
		Cards []BoardCard `json:"cards"`
	}
	err := h.call(ctx, "cards.list", params, &out)
	return out.Cards, err
}

// BotInput is onBotInput's payload: one thing the person said to a bot,
// here or relayed from another device. Like InboxInput it is resent under
// the same ID until answered.
type BotInput struct {
	Bot  string `json:"bot"`
	ID   string `json:"id"`
	Text string `json:"text"`
	TS   string `json:"ts"`
}

// CardAnswer is onCardAnswer's payload: the person's answer (ID) to the
// question on a card.
type CardAnswer struct {
	CardID string `json:"cardId"`
	ID     string `json:"id"`
	Text   string `json:"text"`
}

// CardStopped is onCardStopped's payload: the card was reassigned away or
// cancelled.
type CardStopped struct {
	CardID string `json:"cardId"`
	// Bot is the assignee whose Ticket stops; empty from hosts before it,
	// when the plugin finds the card's holder itself.
	Bot    string `json:"bot,omitempty"`
	Reason string `json:"reason"`
}

// BotsHandler is implemented by plugins that run bots (bots capability).
// The requests are resent until answered, so they must be idempotent and
// answer only once what they took is stored. A plugin without it answers
// them method-not-found.
type BotsHandler interface {
	// OnBotsChanged receives the full list after it changed.
	OnBotsChanged(bots []BotInfo)
	OnBotInput(ctx context.Context, in BotInput) error
	// OnCardAssigned: the card went to a bot living here (or "index") and
	// is queued; by card ID, once.
	OnCardAssigned(ctx context.Context, card BoardCard) error
	OnCardAnswer(ctx context.Context, a CardAnswer) error
	OnCardStopped(ctx context.Context, s CardStopped) error
}

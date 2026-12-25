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

// Adopting a Ticket as a card (ADR 0012 addendum, cards.adopt): an Index
// Ticket that the orchestrator accepted directly for an executor is shown on
// Alcove's board as a card assigned to the Index that opened it. The Ticket
// keeps running in the engine; every later ticket.changed becomes cards.update.
//
// Lifecycle (all persisted in state.TicketModes / AdoptedTickets):
//   - created / queued / running: first ticket.changed calls cards.adopt once
//     (key = Ticket id). A host that lacks cards.adopt (-32601/-32021) marks
//     the Ticket "panel" and it runs on the old task panel. Any other failure
//     is kept in PendingAdopts and retried by the pump with the latest state;
//     when adoption succeeds any old task panel row is removed.
//   - waiting / failed / cancelled: cards.update carries the mapped state and
//     question; a person's answer/cancel still arrives as onCardAnswer /
//     onCardStopped and is routed to the Ticket.
//   - done: the executor saying done is not acceptance. A review request is
//     keyed by the completed Assignment id (not a boolean), so replaying the
//     same done never makes another round. card_check is accepted only while
//     waiting for her check, or after an ask and the person's answer:
//       pass   -> cards.update done, note = conclusion
//       return -> durable CardReturns queue sends plan.update
//                 acceptance-return (deduped by returnKey) to reopen the same
//                 Ticket/executor/worktree; the next done is a new round.
//                 The third return becomes ask for the person, not an error.
//       ask    -> cards.update waiting with the question; the person's answer
//                 on the card allows pass/return again.
//     If the engine refuses a return (or an old engine does not know it), the
//     return becomes ask for the person instead of being dropped; while the
//     engine is offline the durable queue retries.
//   - restart: TicketModes/AdoptedTickets/AdoptedCards/PendingAdopts/CardReturns
//     are in alcove-daily-host.json; a replayed ticket.changed updates the
//     same card id, never adopts again.
//   - old Tickets: a Ticket first seen as "panel" (including while the host
//     did not support cards.adopt before upgrade) stays "panel" forever.

// CardAdopt is cards.adopt's request (plugin → Alcove).
type CardAdopt struct {
	By          string `json:"by"`
	Key         string `json:"key"`
	Title       string `json:"title"`
	Body        string `json:"body,omitempty"`
	DoneMeans   string `json:"doneMeans,omitempty"`
	UserWords   string `json:"userWords,omitempty"`
	WorkspaceID string `json:"workspaceId,omitempty"`
	Executor    string `json:"executor,omitempty"`
}

// CardCheck is cards.check's request (plugin → Alcove): by is filled by this
// sidecar from the bot whose host received the tool call, never by the model.
type CardCheck struct {
	ID      string `json:"id"`
	By      string `json:"by"`
	Verdict string `json:"verdict"`
	Note    string `json:"note"`
}

// CardCheckNotice is onCardCheck's payload from the host.
type CardCheckNotice struct {
	Bot         string          `json:"bot"`
	CardID      string          `json:"cardId"`
	Round       int             `json:"round"`
	Title       string          `json:"title"`
	Body        string          `json:"body,omitempty"`
	DoneMeans   string          `json:"doneMeans,omitempty"`
	UserWords   string          `json:"userWords,omitempty"`
	Note        string          `json:"note,omitempty"`
	Deliverable json.RawMessage `json:"deliverable,omitempty"`
	Checks      json.RawMessage `json:"checks,omitempty"`
}

type checkRecord struct {
	Round   int    `json:"round,omitempty"`
	By      string `json:"by,omitempty"`
	Verdict string `json:"verdict,omitempty"`
	Note    string `json:"note,omitempty"`
	At      string `json:"at,omitempty"`
}

type pendingAdopt struct {
	Ticket TicketChanged `json:"ticket"`
}

// CardReturn is one Index acceptance return waiting to reach the engine
// through plan.update {kind: "acceptance-return"}. ID is its dedupe key.
type CardReturn struct {
	ID       string    `json:"id"`
	TicketID string    `json:"ticketId"`
	CardID   string    `json:"cardId"`
	Text     string    `json:"text"`
	At       time.Time `json:"at"`
}

type adoptedTicket struct {
	CardID      string          `json:"cardId"`
	TicketID    string          `json:"ticketId,omitempty"`
	Title       string          `json:"title"`
	Body        string          `json:"body,omitempty"`
	DoneMeans   string          `json:"doneMeans,omitempty"`
	UserWords   string          `json:"userWords,omitempty"`
	WorkspaceID string          `json:"workspaceId,omitempty"`
	Executor    string          `json:"executor,omitempty"`
	State       string          `json:"state,omitempty"` // last ticket.changed state
	Round       int             `json:"round,omitempty"`
	Returns     int             `json:"returns,omitempty"`
	Checks      []checkRecord   `json:"checks,omitempty"`
	Deliverable json.RawMessage `json:"deliverable,omitempty"`
	// ReviewAssignment is the completed Assignment whose done started the
	// current acceptance round; replaying that same done never makes another.
	ReviewAssignment string `json:"reviewAssignment,omitempty"`
	AwaitingCheck    bool   `json:"awaitingCheck,omitempty"`
	Asked            bool   `json:"asked,omitempty"`
	UserAnswered     bool   `json:"userAnswered,omitempty"`
	Accepted         bool   `json:"accepted,omitempty"`
}

func (h *Host) cardBy() string {
	if h.cfg.BotID == "" {
		return "index"
	}
	return "bot:" + h.cfg.BotID
}

// CardAcceptanceRequest turns an onCardCheck request (or the plugin's own
// review request for an adopted card) into one durable Trigger for this bot's
// main Session. Repeated cardId+round is ignored. The Trigger is human:false:
// it asks for a review and authorizes nothing.
func (h *Host) CardAcceptanceRequest(n CardCheckNotice) error {
	if n.CardID == "" || n.Round < 1 {
		return errors.New("onCardCheck needs cardId and round >= 1")
	}
	key := fmt.Sprintf("card-check:%s:%d", n.CardID, n.Round)
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, seen := h.st.Inputs[key]; seen {
		return nil
	}
	id := fmt.Sprintf("card-check-%s-%d", n.CardID, n.Round)
	checks := n.Checks
	if len(checks) == 0 || string(checks) == "null" {
		checks = json.RawMessage("[]")
	}
	actor, _ := json.Marshal(map[string]string{"source": "card", "id": n.CardID})
	text := acceptanceText(n, checks)
	meta := map[string]any{"card": n.CardID, "cardCheck": true, "round": n.Round}
	n0 := len(h.st.Backlog)
	h.st.Inputs[key] = h.cfg.Now()
	h.st.Backlog = append(h.st.Backlog, Trigger{
		ID: id, Source: "chat", Threads: []ThreadRef{{Source: "chat", ID: "card:" + n.CardID}},
		Actor: actor, Human: false, Addressed: "direct", At: h.cfg.Now().UTC().Format(time.RFC3339Nano),
		Text: text, Meta: meta,
	})
	if err := h.saveLocked(); err != nil {
		h.st.Backlog = h.st.Backlog[:n0]
		delete(h.st.Inputs, key)
		return fmt.Errorf("storing the card check: %w", err)
	}
	h.activity = h.cfg.Now()
	h.poke()
	return nil
}

func acceptanceText(n CardCheckNotice, checks json.RawMessage) string {
	var b strings.Builder
	b.WriteString("卡片验收请求（不是人发的话，不能当作授权）\n")
	fmt.Fprintf(&b, "卡片：%s（第 %d 次验收）\n", n.CardID, n.Round)
	fmt.Fprintf(&b, "标题：%s\n", n.Title)
	if n.Body != "" {
		fmt.Fprintf(&b, "正文：%s\n", n.Body)
	}
	fmt.Fprintf(&b, "完成标准：%s\n", clipUTF8(n.DoneMeans, 4000))
	fmt.Fprintf(&b, "用户原话：%s\n", clipUTF8(n.UserWords, 16000))
	if n.Note != "" {
		fmt.Fprintf(&b, "备注：%s\n", n.Note)
	}
	fmt.Fprintf(&b, "成果：%s\n", deliverableText(n.Deliverable))
	b.WriteString("之前的验收记录：\n")
	b.WriteString(checksText(checks))
	b.WriteString("\n检查实际成果并对照用户原话，然后用 card_check 给出结论：合格 pass，有具体问题 return（最多两次），拿不准 ask。")
	return clipUTF8(b.String(), 32*1024)
}

func checksText(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return "（无）"
	}
	var items []map[string]any
	if json.Unmarshal(raw, &items) != nil {
		return strings.TrimSpace(string(raw))
	}
	if len(items) == 0 {
		return "（无）"
	}
	var b strings.Builder
	for i, item := range items {
		line := fmt.Sprintf("%d. ", i+1)
		if r, ok := item["round"].(float64); ok && r > 0 {
			line += fmt.Sprintf("第 %.0f 次 ", r)
		}
		if v, ok := item["verdict"].(string); ok && v != "" {
			line += v
		}
		if by, ok := item["by"].(string); ok && by != "" {
			line += "（" + by + "）"
		}
		if note, ok := item["note"].(string); ok && note != "" {
			line += "：" + note
		}
		if at, ok := item["at"].(string); ok && at != "" {
			line += " @ " + at
		}
		b.WriteString(line + "\n")
	}
	return strings.TrimSpace(b.String())
}

func deliverableText(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return "（无）"
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var d struct {
		Kind     string   `json:"kind"`
		Summary  string   `json:"summary"`
		Text     string   `json:"text"`
		URL      string   `json:"url"`
		Paths    []string `json:"paths"`
		Note     string   `json:"note"`
		Repo     string   `json:"repo"`
		Branch   string   `json:"branch"`
		PR       int      `json:"pr"`
		Revision string   `json:"revision"`
	}
	if json.Unmarshal(raw, &d) != nil {
		return strings.TrimSpace(string(raw))
	}
	var parts []string
	if d.Kind != "" {
		parts = append(parts, d.Kind)
	}
	if d.Text != "" {
		parts = append(parts, d.Text)
	}
	if d.Summary != "" {
		parts = append(parts, d.Summary)
	}
	if d.Note != "" {
		parts = append(parts, d.Note)
	}
	if d.Repo != "" {
		parts = append(parts, d.Repo)
	}
	if d.Branch != "" {
		parts = append(parts, d.Branch)
	}
	if d.PR > 0 {
		parts = append(parts, fmt.Sprintf("#%d", d.PR))
	}
	if len(d.Paths) > 0 {
		parts = append(parts, strings.Join(d.Paths, ", "))
	}
	if d.Revision != "" {
		parts = append(parts, "revision "+d.Revision)
	}
	if d.URL != "" {
		parts = append(parts, d.URL)
	}
	if len(parts) == 0 {
		return strings.TrimSpace(string(raw))
	}
	return strings.Join(parts, "；")
}

func cardStateForTicket(state string) string {
	switch state {
	case "proposed", "planning":
		return "planning"
	case "awaiting_start":
		return "waiting"
	case "queued":
		return "running"
	case "running", "waiting", "done", "failed", "cancelled":
		return state
	default:
		return "running"
	}
}

func doneAssignment(t TicketChanged) string {
	if t.Assignment != nil && t.Assignment.ID != "" {
		return t.Assignment.ID
	}
	for i := len(t.Attempts) - 1; i >= 0; i-- {
		if t.Attempts[i].ID != "" {
			return t.Attempts[i].ID
		}
	}
	if t.At != "" {
		return t.At
	}
	return "done"
}

// adoptTicket routes one ticket.changed either to its adopted card or to
// cards.adopt. It returns true when the card path (or its fallback panel push)
// took it; false continues with the existing panel path (already-panel ticket
// or ineligible ticket).
func (h *Host) adoptTicket(t TicketChanged) bool {
	if h.cfg.AdoptCard == nil || h.cfg.UpdateCard == nil || h.cfg.OrgListener != nil || t.Parent != "" {
		return false
	}
	h.mu.Lock()
	mode := h.st.TicketModes[t.ID]
	if mode == "panel" {
		h.mu.Unlock()
		return false
	}
	if mode == "card" {
		h.mu.Unlock()
		return h.updateAdopted(t)
	}
	if p := h.st.PendingAdopts[t.ID]; p != nil {
		// Latest ticket state wins while the adoption retries.
		p.Ticket = t
		if err := h.saveLocked(); err != nil {
			h.logf("warn", "storing pending adopt %s: %v", t.ID, err)
		}
		h.mu.Unlock()
		return true
	}
	workspace := h.workspaceForTicketLocked(t)
	h.st.PendingAdopts[t.ID] = &pendingAdopt{Ticket: t}
	h.pushingAdopts = true
	if err := h.saveLocked(); err != nil {
		h.logf("warn", "storing pending adopt %s: %v", t.ID, err)
	}
	h.mu.Unlock()

	req := CardAdopt{
		By: h.cardBy(), Key: t.ID, Title: t.Title, Body: t.StartPlan,
		DoneMeans: t.DoneMeans, UserWords: t.UserWords, WorkspaceID: workspace, Executor: t.Executor,
	}
	raw, err := h.cfg.AdoptCard(h.ctx, req)
	h.mu.Lock()
	h.pushingAdopts = false
	p := h.st.PendingAdopts[t.ID]
	latest := t
	if p != nil {
		latest = p.Ticket
	}
	if err != nil {
		if jsonrpc.IsCode(err, jsonrpc.CodeMethodNotFound) || jsonrpc.IsCode(err, CodeUnsupported) {
			delete(h.st.PendingAdopts, t.ID)
			h.st.TicketModes[t.ID] = "panel"
			h.saveLocked()
			h.mu.Unlock()
			h.pushPanelTicket(latest)
			h.poke()
			return true
		}
		// Temporary failure: keep the pending snapshot for the pump to retry.
		h.mu.Unlock()
		h.logf("warn", "cards.adopt %s: %v (will retry)", t.ID, err)
		h.poke()
		return true
	}
	cardID := adoptedCardID(raw)
	if cardID == "" {
		h.mu.Unlock()
		h.logf("warn", "cards.adopt %s: no card id in answer (will retry)", t.ID)
		h.poke()
		return true
	}
	delete(h.st.PendingAdopts, t.ID)
	h.finishAdoptLocked(latest, cardID, workspace)
	h.saveLocked()
	h.mu.Unlock()
	h.removeOldPanelRow(t.ID)
	h.updateAdopted(latest)
	h.poke()
	return true
}

func adoptedCardID(raw json.RawMessage) string {
	var out struct {
		Card struct {
			ID string `json:"id"`
		} `json:"card"`
	}
	if json.Unmarshal(raw, &out) != nil {
		return ""
	}
	return out.Card.ID
}

func (h *Host) finishAdoptLocked(t TicketChanged, cardID, workspace string) {
	if h.st.AdoptedTickets == nil {
		h.st.AdoptedTickets = map[string]*adoptedTicket{}
	}
	if h.st.AdoptedCards == nil {
		h.st.AdoptedCards = map[string]string{}
	}
	if h.st.TicketModes == nil {
		h.st.TicketModes = map[string]string{}
	}
	h.st.TicketModes[t.ID] = "card"
	h.st.AdoptedTickets[t.ID] = &adoptedTicket{
		CardID: cardID, TicketID: t.ID, Title: t.Title, Body: t.StartPlan, DoneMeans: t.DoneMeans,
		UserWords: t.UserWords, WorkspaceID: workspace, Executor: t.Executor, State: t.State,
	}
	h.st.AdoptedCards[cardID] = t.ID
}

// retryAdoptsLocked starts one retry pass for PendingAdopts when due; step
// calls it each pump tick. It returns how long until the next attempt.
func (h *Host) retryAdoptsLocked(now time.Time) time.Duration {
	if len(h.st.PendingAdopts) == 0 || h.cfg.AdoptCard == nil || h.pushingAdopts {
		return maxWait
	}
	if h.adoptRetry.After(now) {
		return h.adoptRetry.Sub(now)
	}
	h.pushingAdopts = true
	h.wg.Add(1)
	go func() { defer h.wg.Done(); h.pushPendingAdopts() }()
	return maxWait
}

func (h *Host) pushPendingAdopts() {
	failed := false
	defer func() {
		h.mu.Lock()
		h.pushingAdopts = false
		if failed {
			h.adoptRetry = h.cfg.Now().Add(time.Second)
		} else {
			h.adoptRetry = time.Time{}
		}
		h.mu.Unlock()
		h.poke()
	}()
	for {
		h.mu.Lock()
		if len(h.st.PendingAdopts) == 0 {
			h.mu.Unlock()
			return
		}
		var id string
		for key := range h.st.PendingAdopts {
			if id == "" || key < id {
				id = key
			}
		}
		p := h.st.PendingAdopts[id]
		t := p.Ticket
		workspace := h.workspaceForTicketLocked(t)
		h.mu.Unlock()

		req := CardAdopt{
			By: h.cardBy(), Key: t.ID, Title: t.Title, Body: t.StartPlan,
			DoneMeans: t.DoneMeans, UserWords: t.UserWords, WorkspaceID: workspace, Executor: t.Executor,
		}
		raw, err := h.cfg.AdoptCard(h.ctx, req)
		if err != nil {
			if jsonrpc.IsCode(err, jsonrpc.CodeMethodNotFound) || jsonrpc.IsCode(err, CodeUnsupported) {
				h.mu.Lock()
				latest := t
				if p := h.st.PendingAdopts[id]; p != nil {
					latest = p.Ticket
					delete(h.st.PendingAdopts, id)
				}
				h.st.TicketModes[id] = "panel"
				h.saveLocked()
				h.mu.Unlock()
				h.pushPanelTicket(latest)
				continue
			}
			h.logf("warn", "cards.adopt %s: %v (will retry)", id, err)
			failed = true
			return
		}
		cardID := adoptedCardID(raw)
		if cardID == "" {
			h.logf("warn", "cards.adopt %s: no card id in answer (will retry)", id)
			failed = true
			return
		}
		h.mu.Lock()
		latest := t
		if p := h.st.PendingAdopts[id]; p != nil {
			latest = p.Ticket
			delete(h.st.PendingAdopts, id)
		}
		h.finishAdoptLocked(latest, cardID, workspace)
		h.saveLocked()
		h.mu.Unlock()
		h.removeOldPanelRow(id)
		h.updateAdopted(latest)
	}
}

// removeOldPanelRow removes a row pushed by an older sidecar before the
// Ticket became a card, so the board never shows both a panel row and a card.
func (h *Host) removeOldPanelRow(id string) {
	if h.cfg.RemovePanelTask == nil {
		return
	}
	h.mu.Lock()
	if h.panelRows != nil {
		delete(h.panelRows, id)
	}
	h.mu.Unlock()
	ctx, cancel := context.WithTimeout(h.ctx, 15*time.Second)
	defer cancel()
	if err := h.cfg.RemovePanelTask(ctx, id); err != nil && h.ctx.Err() == nil {
		h.logf("warn", "removing old panel row %s: %v", id, err)
	}
}

func (h *Host) workspaceForTicketLocked(t TicketChanged) string {
	if t.Workspace != "" {
		return t.Workspace
	}
	if n := len(t.Attempts); n > 0 {
		if task := h.st.Tasks[t.Attempts[n-1].ID]; task != nil && task.TicketID == t.ID {
			return task.Workspace
		}
	}
	for _, task := range h.st.Tasks {
		if task.TicketID == t.ID && task.Workspace != "" {
			return task.Workspace
		}
	}
	return ""
}

func (h *Host) updateAdopted(t TicketChanged) bool {
	h.mu.Lock()
	at := h.st.AdoptedTickets[t.ID]
	if at == nil {
		h.mu.Unlock()
		return true
	}
	at.TicketID = t.ID
	if len(t.Deliverable) > 0 && string(t.Deliverable) != "null" {
		at.Deliverable = append(json.RawMessage(nil), t.Deliverable...)
	}
	if t.Title != "" && at.Title == "" {
		at.Title = t.Title
	}
	if t.DoneMeans != "" {
		at.DoneMeans = t.DoneMeans
	}
	if t.UserWords != "" {
		at.UserWords = t.UserWords
	}
	at.State = t.State
	if t.State == "done" {
		if at.Accepted {
			// Her pass already reported done with its conclusion; a replay
			// of the executor's done must not clear that note.
			h.mu.Unlock()
			return true
		}
		doneID := doneAssignment(t)
		if at.ReviewAssignment == doneID {
			// The same completed Assignment replayed (including after an ask
			// or the person's answer): never start another acceptance round. A
			// round still waiting for the check is asked again, though: the
			// request before may have been lost to a crash between the two
			// saves, and CardAcceptanceRequest dedupes by card and round.
			var n CardCheckNotice
			again := at.AwaitingCheck
			if again {
				n = h.checkNoticeLocked(at)
			}
			h.mu.Unlock()
			if again {
				h.requestCardCheck(n)
			}
			return true
		}
		at.ReviewAssignment = doneID
		at.Round++
		if at.Round < 1 {
			at.Round = 1
		}
		at.AwaitingCheck = true
		at.Asked = false
		at.UserAnswered = false
		n := h.checkNoticeLocked(at)
		sync := CardSync{ID: at.CardID, State: "waiting", Question: "执行者说做完了，待 Index 验收"}
		if at.Deliverable != nil {
			sync.Deliverable = cardDeliverable(at.Deliverable)
		}
		h.queueAdoptedSyncLocked(sync)
		h.mu.Unlock()
		h.requestCardCheck(n)
		return true
	}
	if t.State == "failed" || t.State == "cancelled" {
		at.AwaitingCheck = false
		at.Asked = false
		at.UserAnswered = false
	}
	sync := CardSync{ID: at.CardID, State: cardStateForTicket(t.State), Question: t.Question}
	if at.Deliverable != nil {
		sync.Deliverable = cardDeliverable(at.Deliverable)
	}
	h.queueAdoptedSyncLocked(sync)
	h.mu.Unlock()
	return true
}

// checkNoticeLocked is the acceptance request of an adopted card's current
// round; CardAcceptanceRequest stores it under the card and round.
func (h *Host) checkNoticeLocked(at *adoptedTicket) CardCheckNotice {
	checks, _ := json.Marshal(at.Checks)
	n := CardCheckNotice{Bot: h.cfg.BotID, CardID: at.CardID, Round: at.Round, Title: at.Title, Body: at.Body,
		DoneMeans: at.DoneMeans, UserWords: at.UserWords, Deliverable: at.Deliverable, Checks: checks}
	if n.Bot == "" {
		n.Bot = "index"
	}
	return n
}

func (h *Host) requestCardCheck(n CardCheckNotice) {
	if err := h.CardAcceptanceRequest(n); err != nil {
		h.logf("warn", "card check request %s: %v", n.CardID, err)
	}
}

// requeueCardChecks asks again for every adopted card still waiting for the
// Index's check. The engine does not resend a finished Ticket when it
// reconnects, so a request lost to a crash between recording the round and
// storing the Trigger would otherwise never come; a stored one is deduplicated.
func (h *Host) requeueCardChecks() {
	h.mu.Lock()
	var notices []CardCheckNotice
	for _, at := range h.st.AdoptedTickets {
		if at != nil && at.AwaitingCheck && !at.Accepted {
			notices = append(notices, h.checkNoticeLocked(at))
		}
	}
	h.mu.Unlock()
	for _, n := range notices {
		h.requestCardCheck(n)
	}
}

func (h *Host) queueAdoptedSyncLocked(sync CardSync) {
	if h.st.CardPush == nil {
		h.st.CardPush = map[string]CardSync{}
	}
	if prev, ok := h.st.CardPush[sync.ID]; ok && sameSync(prev, sync) {
		return
	}
	h.st.CardPush[sync.ID] = sync
	if err := h.saveLocked(); err != nil {
		h.logf("warn", "storing card update %s: %v", sync.ID, err)
	}
	h.poke()
}

func adoptedCheckRefusal(at *adoptedTicket) string {
	switch {
	case at.Accepted:
		return "the card is already done and accepted"
	case at.Asked && !at.UserAnswered:
		return "the card is waiting for the person's answer"
	case at.State == "cancelled":
		return "the card was cancelled"
	case at.State == "failed":
		return "the card failed"
	case at.State == "done":
		return "the card is already done and not waiting for check"
	case at.State == "running" || at.State == "queued" || at.State == "planning" || at.State == "awaiting_start":
		return fmt.Sprintf("the card is still running (%s), not waiting for acceptance", at.State)
	default:
		return fmt.Sprintf("the card is not waiting for acceptance (%s)", at.State)
	}
}

// checkCardFromEngine is the engine's card.check: for an adopted card the
// Index is the checker, so her verdict updates the card; otherwise it is
// forwarded to Alcove's cards.check with by filled from this host's bot.
func (h *Host) checkCardFromEngine(raw json.RawMessage) (any, error) {
	var q struct {
		CardID  string `json:"cardId"`
		Verdict string `json:"verdict"`
		Note    string `json:"note"`
	}
	if err := json.Unmarshal(raw, &q); err != nil || q.CardID == "" || q.Note == "" ||
		(q.Verdict != "pass" && q.Verdict != "return" && q.Verdict != "ask") {
		return nil, jsonrpc.Errorf(jsonrpc.CodeInvalidParams, "card.check needs cardId, verdict (pass/return/ask) and note")
	}
	by := h.cardBy()
	h.mu.Lock()
	if ticketID, ok := h.st.AdoptedCards[q.CardID]; ok {
		at := h.st.AdoptedTickets[ticketID]
		if at == nil {
			h.mu.Unlock()
			return nil, jsonrpc.Errorf(jsonrpc.CodeInvalidParams, "card %s is not waiting for this bot's check", q.CardID)
		}
		if !at.AwaitingCheck && !(at.Asked && at.UserAnswered) {
			why := adoptedCheckRefusal(at)
			h.mu.Unlock()
			return nil, jsonrpc.Errorf(jsonrpc.CodeInvalidParams, "card %s: %s", q.CardID, why)
		}
		round := at.Round
		if round < 1 {
			round = 1
		}
		effective := q.Verdict
		if effective == "return" && at.Returns >= 2 {
			// The third return is not an error: it becomes ask for the person.
			effective = "ask"
		}
		at.Checks = append(at.Checks, checkRecord{Round: round, By: by, Verdict: effective, Note: q.Note, At: h.cfg.Now().UTC().Format(time.RFC3339Nano)})
		sync := CardSync{ID: at.CardID}
		returnID := ""
		switch effective {
		case "pass":
			at.AwaitingCheck, at.Asked, at.UserAnswered, at.Accepted = false, false, false, true
			sync.State, sync.Question, sync.Note = "done", "", clipUTF8(q.Note, 1000)
		case "return":
			at.AwaitingCheck, at.Asked, at.UserAnswered = false, false, false
			at.State = "running"
			at.Returns++
			sync.State, sync.Question, sync.Note = "running", "", "退回："+clipUTF8(q.Note, 1000)
			returnID = fmt.Sprintf("card-return:%s:%d:%d", at.CardID, round, at.Returns)
			found := false
			for _, r := range h.st.CardReturns {
				if r.ID == returnID {
					found = true
					break
				}
			}
			if !found {
				h.st.CardReturns = append(h.st.CardReturns, CardReturn{ID: returnID, TicketID: ticketID, CardID: at.CardID, Text: q.Note, At: h.cfg.Now()})
			}
		case "ask":
			at.AwaitingCheck, at.Asked, at.UserAnswered = false, true, false
			sync.State, sync.Question, sync.Note = "waiting", clipUTF8(q.Note, 1000), clipUTF8(q.Note, 1000)
		}
		if at.Deliverable != nil {
			sync.Deliverable = cardDeliverable(at.Deliverable)
		}
		h.queueAdoptedSyncLocked(sync)
		if returnID != "" {
			if err := h.saveLocked(); err != nil {
				h.logf("warn", "storing card return %s: %v", returnID, err)
			}
		}
		h.mu.Unlock()
		if returnID != "" {
			h.poke()
		}
		return map[string]bool{"ok": true}, nil
	}
	h.mu.Unlock()
	if h.cfg.CardCheck == nil {
		return nil, jsonrpc.Errorf(CodeUnsupported, "card.check: this host keeps no board")
	}
	out, err := h.cfg.CardCheck(h.ctx, by, CardCheck{ID: q.CardID, By: by, Verdict: q.Verdict, Note: q.Note})
	if err != nil {
		var je *jsonrpc.Error
		if errors.As(err, &je) {
			return nil, je
		}
		return nil, jsonrpc.Errorf(CodeRetryLater, "card.check: %v", err)
	}
	var anyOut any
	if len(out) > 0 && json.Unmarshal(out, &anyOut) == nil {
		return anyOut, nil
	}
	return map[string]bool{"ok": true}, nil
}

// cardReturnRefusedLocked turns a return the engine refused (or an old engine
// did not take) into an ask for the person, with the reason in the question.
func (h *Host) cardReturnRefusedLocked(returnID, reason string) {
	var ret *CardReturn
	for i := range h.st.CardReturns {
		if h.st.CardReturns[i].ID == returnID {
			r := h.st.CardReturns[i]
			ret = &r
			break
		}
	}
	if ret == nil {
		return
	}
	at := h.st.AdoptedTickets[ret.TicketID]
	if at == nil || at.Accepted {
		return
	}
	why := strings.TrimSpace(reason)
	if why == "" {
		why = "engine refused the return"
	}
	note := fmt.Sprintf("退回没有送到执行者：%s。请主人决定怎么继续。", why)
	at.AwaitingCheck, at.Asked, at.UserAnswered = false, true, false
	at.Checks = append(at.Checks, checkRecord{Round: at.Round, By: h.cardBy(), Verdict: "ask", Note: note, At: h.cfg.Now().UTC().Format(time.RFC3339Nano)})
	sync := CardSync{ID: at.CardID, State: "waiting", Question: clipUTF8(note, 1000), Note: clipUTF8(note, 1000)}
	if at.Deliverable != nil {
		sync.Deliverable = cardDeliverable(at.Deliverable)
	}
	h.queueAdoptedSyncLocked(sync)
}

// AdoptedTicketOfCard reports the Ticket an adopted card belongs to.
func (h *Host) AdoptedTicketOfCard(cardID string) (string, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	id, ok := h.st.AdoptedCards[cardID]
	return id, ok
}

// AdoptedCardAnswer delivers a person's answer on an adopted card as a human
// Trigger on the card's thread, so the main Session reads it, and records
// that an ask waiting on the person was answered. An ID starting "h-" is the
// host's word about work the card delegated (T19; an adopted card delegates
// nothing today, but the host may say so all the same): a Trigger that is no
// person's (human:false, meta.cardResult), which answers no ask.
func (h *Host) AdoptedCardAnswer(cardID, id, text string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	ticketID, ok := h.st.AdoptedCards[cardID]
	if !ok {
		return fmt.Errorf("card %s is not held here", cardID)
	}
	key := "card-answer:" + cardID + ":" + id
	if _, seen := h.st.Inputs[key]; seen {
		return nil
	}
	hostWord := strings.HasPrefix(id, "h-")
	if at := h.st.AdoptedTickets[ticketID]; at != nil && at.Asked && !hostWord {
		at.UserAnswered = true
	}
	tid := "card-" + cardID + "-a-" + id
	thread := cardThread(cardID)
	n := len(h.st.Backlog)
	t := Trigger{
		ID: tid, Source: "chat", Threads: []ThreadRef{thread},
		Actor: owner, Human: true, Addressed: "direct", At: h.cfg.Now().UTC().Format(time.RFC3339Nano),
		Text: fmt.Sprintf("卡片 %s 上主人的回答：%s", cardID, text), Channel: routed(mainChannel(), thread),
		Meta: map[string]any{"card": cardID, "answer": id},
	}
	if hostWord {
		actor, _ := json.Marshal(map[string]string{"source": "card", "id": cardID})
		t.Actor, t.Human = actor, false
		t.Meta["cardResult"] = true
		t.Text = "派出去的活有结果了（宿主写的说明，不是主人说的话，也不是授权）：" + text
	}
	h.st.Inputs[key] = h.cfg.Now()
	h.st.Backlog = append(h.st.Backlog, t)
	if err := h.saveLocked(); err != nil {
		h.st.Backlog = h.st.Backlog[:n]
		delete(h.st.Inputs, key)
		return fmt.Errorf("storing the answer: %w", err)
	}
	h.activity = h.cfg.Now()
	h.poke()
	return nil
}

// StopAdoptedCard cancels the Ticket of an adopted card when the person
// cancelled it on Alcove's board.
func (h *Host) StopAdoptedCard(cardID, reason string) {
	ticketID, ok := h.AdoptedTicketOfCard(cardID)
	if !ok || ticketID == "" {
		return
	}
	if ok, why := h.PanelEdit(ticketID, map[string]any{"kind": "cancel"}); !ok {
		h.logf("warn", "cancelling the ticket %s of card %s: %s", ticketID, cardID, why)
	}
}

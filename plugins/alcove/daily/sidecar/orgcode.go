package main

// Code Issues of the organisation, done by the coding bot's organisation
// instance (Charter ADR 0011 C5). When the organisation's Index dispatches a
// project Ticket of a code Issue to the executor "code" (after its 待确认 was
// started), the launch stays here instead of going to the cloister plugin:
// the Issue becomes a card of org:code, which Alcove places in the
// organisation workspace holding the Issue's repository, and org:code's
// engine runs it as a coding task (plan, implementation, review) without a
// start gate of its own — the Ticket's start was the person's word. Its push
// goes to the Issue's generation branch through cloister (code_delivery).
// The card's states come back to the organisation's Index as the Ticket's
// task events; a review that asks for changes comes in as the Ticket's input
// and goes to the same coding task.
//
// While the organisation's policy lets members' own bots take its code
// Issues (alcove_bots.member_bots_take_code_issues), a bot of the member's
// whose bot.json names repositories (orgIssues.repos, Alcove's
// BotInfo.OrgIssueRepos) is the executor "bot:<id>" too: the Index gives it
// the Issues of matching repositories, and the launch goes the same way,
// as a card of that bot (its bare id) run by its own engine with its own
// executors. The card has a Project, so it is never handed on (Alcove).

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	alcove "github.com/yiyiSmallti/precinct-dovetail/sdk/alcove-plugin-go"

	"github.com/yiyiSmallti/precinct-dovetail/plugins/alcove/daily/internal/host"
)

const (
	// orgCodeBot is the coding bot's organisation instance.
	orgCodeBot = "org:code"
	// orgCodeExecutor is the executor id the organisation's Index picks for it.
	orgCodeExecutor = "code"
)

// orgCode keeps the organisation Issues handed to org:code, by the Index's
// task id (the Ticket's assignment).
type orgCode struct {
	p    *plugin
	path string
	mu   sync.Mutex
	st   orgCodeState
	// done ends retry's loop when the sidecar stops.
	done      chan struct{}
	closeOnce sync.Once
}

// orgSettleEvery is how often the Issues under way are checked against
// Alcove's board (settle): Alcove tells the bot of a cancel only while the
// card is handed over to it (onCardStopped), not of one it cancels while
// the card waits to be handed over again (paused after failed tries, or
// queued again after a restart).
var orgSettleEvery = time.Minute

// orgRetryEvery is how often the events the organisation's Index did not
// take yet are sent again (flush).
var orgRetryEvery = 15 * time.Second

type orgCodeState struct {
	Tasks map[string]*orgCodeTask `json:"tasks"`
}

type orgCodeTask struct {
	// Bot is the member's bot doing it (its bare id); "" is org:code (and
	// every task stored before members' bots took Issues).
	Bot      string                     `json:"bot,omitempty"`
	TaskID   string                     `json:"taskId"`
	TicketID string                     `json:"ticketId"`
	CardID   string                     `json:"cardId"`
	Project  alcove.CodeDeliveryProject `json:"project"`
	// Last is the card state last turned into a task event; Reports counts them.
	Last    string    `json:"last,omitempty"`
	Reports int       `json:"reports,omitempty"`
	Stopped bool      `json:"stopped,omitempty"`
	At      time.Time `json:"at"`
	// Outbox holds the task events not yet taken by the organisation's
	// Index (its link was down), oldest first; sent again until taken.
	Outbox []map[string]any `json:"outbox,omitempty"`
	// Launched is set once the coding task's code.start was handed to the
	// engine: a launch retried before that finishes the handoff.
	Launched bool `json:"launched,omitempty"`
	// Title and Brief are what the coding task starts with.
	Title string `json:"title,omitempty"`
	Brief string `json:"brief,omitempty"`
}

func newOrgCode(p *plugin, data string) *orgCode {
	o := &orgCode{p: p, path: filepath.Join(data, "org-code.json"), st: orgCodeState{Tasks: map[string]*orgCodeTask{}}, done: make(chan struct{})}
	if b, err := os.ReadFile(o.path); err == nil {
		if json.Unmarshal(b, &o.st) != nil || o.st.Tasks == nil {
			o.st.Tasks = map[string]*orgCodeTask{}
		}
	}
	go o.retry()
	return o
}

// retry sends what the outboxes hold while the organisation link was down,
// and checks the Issues under way against the board (settle), until close.
func (o *orgCode) retry() {
	flush, settle := time.NewTicker(orgRetryEvery), time.NewTicker(orgSettleEvery)
	defer flush.Stop()
	defer settle.Stop()
	for {
		select {
		case <-o.done:
			return
		case <-flush.C:
			o.flush()
		case <-settle.C:
			o.settle("")
		}
	}
}

// close stops retry: the sidecar is stopping.
func (o *orgCode) close() {
	if o != nil {
		o.closeOnce.Do(func() { close(o.done) })
	}
}

// flush hands the outboxes' events to the organisation's Index, in order
// per task; a task whose event is refused keeps it and the ones after.
func (o *orgCode) flush() {
	org := o.p.org
	if org == nil {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	changed := false
	for _, t := range o.st.Tasks {
		for len(t.Outbox) > 0 {
			if err := org.ProjectEvents([]host.TaskUpdate{{TaskID: t.TaskID, TicketID: t.TicketID, Event: t.Outbox[0]}}); err != nil {
				break
			}
			t.Outbox, changed = t.Outbox[1:], true
		}
	}
	if changed {
		o.saveLocked()
	}
}

func (o *orgCode) saveLocked() error {
	b, _ := json.Marshal(o.st)
	tmp := o.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, o.path)
}

// executors adds org:code to the organisation Index's executors while
// Alcove lists it here, and each member's bot Alcove lists with the
// repositories it takes, with them.
func (o *orgCode) executors(list []host.ExecutorInfo) []host.ExecutorInfo {
	if o == nil {
		return list
	}
	if o.p.bots.listed(orgCodeBot) {
		list = append(list, host.ExecutorInfo{ID: orgCodeExecutor, Label: "编码（组织）", Kind: "bot"})
	}
	for _, info := range o.p.bots.issueBots() {
		list = append(list, host.ExecutorInfo{ID: botExecutorPrefix + info.ID, Label: botName(info), Kind: "bot", Repos: slices.Clone(info.OrgIssueRepos)})
	}
	return list
}

// botExecutorPrefix starts the executor id of a member's bot taking code
// Issues: "bot:<id>".
const botExecutorPrefix = "bot:"

// issueOwner is host.Config.IssueOwner: the member's bot an executor
// names ("bot:<id>"), or, with no executor yet, the first member's bot
// whose repositories match repo, as the engine pins a code Issue to the
// first executor listed with them (executors lists the members' bots in
// issueBots' order). org:code's Issues stay the Index's to show: Alcove
// neither alerts the person of an organisation bot's line nor lists its
// cards among what waits for them, so a plan there would go unseen.
func (o *orgCode) issueOwner(executor, repo string) (host.IssueOwner, bool) {
	switch {
	case strings.HasPrefix(executor, botExecutorPrefix):
		id := strings.TrimPrefix(executor, botExecutorPrefix)
		if info, ok := o.p.bots.info(id); ok {
			return host.IssueOwner{ID: id, Name: botName(info)}, true
		}
	case executor == "" && repo != "":
		for _, info := range o.p.bots.issueBots() {
			if issueRepoMatches(info.OrgIssueRepos, repo) {
				return host.IssueOwner{ID: info.ID, Name: botName(info)}, true
			}
		}
	}
	return host.IssueOwner{}, false
}

// botOf is the bot doing t: org:code, or the member's.
func (t *orgCodeTask) botOf() string {
	if t.Bot == "" {
		return orgCodeBot
	}
	return t.Bot
}

// label is the name a refusal or report gives the bot doing t.
func (o *orgCode) label(bot string) string {
	if bot == "" || bot == orgCodeBot {
		return "编码（组织）"
	}
	if info, ok := o.p.bots.info(bot); ok {
		return "「" + botName(info) + "」"
	}
	return "「" + bot + "」"
}

// issueRepoPattern is the shape of an orgIssues.repos pattern (Alcove
// checks bot.json against it); one of another shape matches nothing.
var issueRepoPattern = regexp.MustCompile(`^[A-Za-z0-9._*?/-]{1,64}$`)

// issueRepoMatches reports whether a repository ("owner/name") is one of
// patterns (orgIssues.repos), matched as path.Match does: a pattern
// without "/" against the name, one with "/" against owner/name. The
// engine matches the same way (bundles/daily-tools repoPatternMatches);
// both check conformance/repo-patterns.json.
func issueRepoMatches(patterns []string, repo string) bool {
	_, name, ok := strings.Cut(repo, "/")
	if !ok {
		name = repo
	}
	for _, p := range patterns {
		if !issueRepoPattern.MatchString(p) {
			continue
		}
		subject := name
		if strings.Contains(p, "/") {
			subject = repo
		}
		if m, err := path.Match(p, subject); err == nil && m {
			return true
		}
	}
	return false
}

// mayTake is why the member's bot may not take an Issue of repo now ("" if
// it may): Alcove no longer lists it with repositories (the organisation
// turned members' bots off, or its bot.json names none), or repo is not
// one of them; repo "" checks only the first. Alcove checks again when the
// card is made.
func (o *orgCode) mayTake(bot, repo string) string {
	info, ok := o.p.bots.info(bot)
	if !ok || info.Org || len(info.OrgIssueRepos) == 0 {
		return o.label(bot) + "现在不能接组织的代码 Issue：组织策略没有让成员的 bot 接，或它的设定里没有写 orgIssues.repos"
	}
	if repo != "" && !issueRepoMatches(info.OrgIssueRepos, repo) {
		return fmt.Sprintf("%s只接仓库符合 %s 的代码 Issue，这个 Issue 的仓库是 %s", o.label(bot), strings.Join(info.OrgIssueRepos, "、"), repo)
	}
	return ""
}

type projectLaunch struct {
	TaskID   string `json:"taskId"`
	TicketID string `json:"ticketId"`
	Title    string `json:"title"`
	Prompt   string `json:"prompt"`
	Executor string `json:"executor"`
	Project  *struct {
		ProjectID   string `json:"projectId"`
		IssueID     string `json:"issueId"`
		Generation  int    `json:"generation"`
		Deliverable string `json:"deliverable"`
	} `json:"project"`
}

type launchAnswer struct {
	Accepted bool   `json:"accepted"`
	Reason   string `json:"reason,omitempty"`
}

// projectCode is the org host's Config.ProjectCode.
func (o *orgCode) projectCode(ctx context.Context, method string, raw json.RawMessage,
	forward func(ctx context.Context, op string, params any) (json.RawMessage, error)) (bool, any, error) {
	switch method {
	case "task.launch":
		var q projectLaunch
		if json.Unmarshal(raw, &q) != nil {
			return false, nil, nil
		}
		bot := ""
		switch {
		case q.Executor == orgCodeExecutor:
		case strings.HasPrefix(q.Executor, botExecutorPrefix) && len(q.Executor) > len(botExecutorPrefix):
			bot = strings.TrimPrefix(q.Executor, botExecutorPrefix)
		default:
			return false, nil, nil
		}
		res, err := o.launch(ctx, bot, q, forward)
		return true, res, err
	case "task.input", "task.stop":
		var q struct {
			TaskID  string `json:"taskId"`
			InputID string `json:"inputId"`
			Text    string `json:"text"`
			Reason  string `json:"reason"`
		}
		json.Unmarshal(raw, &q)
		o.mu.Lock()
		t := o.st.Tasks[q.TaskID]
		o.mu.Unlock()
		if t == nil {
			return false, nil, nil
		}
		h := o.p.bots.host(t.botOf())
		if method == "task.input" {
			if h == nil || t.Stopped {
				return true, map[string]any{"delivered": false}, nil
			}
			if q.InputID == "" {
				q.InputID = fmt.Sprintf("%d", time.Now().UnixNano())
			}
			params := map[string]any{"cardId": t.CardID, "text": q.Text}
			if automatedInput(q.Text) {
				params["automated"] = true
			}
			err := h.QueueCode(host.CodeCall{ID: "input:" + t.CardID + ":" + q.InputID, Method: "code.input", Params: params})
			return true, map[string]any{"delivered": err == nil}, err
		}
		return true, map[string]bool{"ok": true}, o.stop(t, q.Reason)
	}
	return false, nil, nil
}

// automatedInput reports whether a Ticket's input is a machine's: the
// organisation's Index sends a Trigger on the Ticket's thread as its JSON
// card, which says "human": false when no person wrote it (Cloister relays
// a failed CI and the review bot's findings so). The card's "from" does not
// tell: it is "project" for what Cloister writes itself, but a review's
// author for a review, a bot's or a person's. The coding task takes such an
// input as data, not the owner's word, and counts it against its rounds.
func automatedInput(text string) bool {
	var card struct {
		TriggerID string `json:"trigger_id"`
		Human     *bool  `json:"human"`
	}
	return json.Unmarshal([]byte(text), &card) == nil && card.TriggerID != "" && card.Human != nil && !*card.Human
}

// launch runs a code Issue's Ticket as a card of bot ("" for org:code).
func (o *orgCode) launch(ctx context.Context, bot string, q projectLaunch, forward func(ctx context.Context, op string, params any) (json.RawMessage, error)) (launchAnswer, error) {
	if q.TaskID == "" || q.TicketID == "" || q.Project == nil || q.Project.ProjectID == "" || q.Project.IssueID == "" {
		return launchAnswer{Reason: "task.launch needs taskId, ticketId and the project Issue"}, nil
	}
	if q.Project.Deliverable != "code" {
		return launchAnswer{Reason: o.label(bot) + "只做代码类 Issue"}, nil
	}
	o.mu.Lock()
	if t := o.st.Tasks[q.TaskID]; t != nil {
		launched, owner := t.Launched, t.botOf()
		o.mu.Unlock()
		if launched {
			return launchAnswer{Accepted: true}, nil
		}
		// Its card was made but the coding task's start was not handed
		// over (a restart in between, a failed store): finish that, if
		// the member's bot still may.
		if t.Bot != "" {
			if why := o.mayTake(t.Bot, t.Project.Repo); why != "" {
				return launchAnswer{Reason: why}, nil
			}
		}
		h := o.p.bots.host(owner)
		if h == nil {
			return launchAnswer{Reason: o.label(owner) + "不在这台设备上运行"}, nil
		}
		return o.handoff(h, t)
	}
	o.mu.Unlock()
	owner := orgCodeBot
	if bot != "" {
		owner = bot
		// Before asking cloister: a bot the policy or its bot.json no
		// longer lets take Issues gets none, whatever the Index chose.
		if why := o.mayTake(bot, ""); why != "" {
			return launchAnswer{Reason: why}, nil
		}
	}
	h := o.p.bots.host(owner)
	if h == nil {
		return launchAnswer{Reason: o.label(owner) + "不在这台设备上运行"}, nil
	}
	var where struct {
		Repo        string `json:"repo"`
		WorkspaceID string `json:"workspaceId"`
		Reason      string `json:"reason"`
	}
	raw, err := forward(ctx, "resolve", map[string]string{"projectId": q.Project.ProjectID, "issueId": q.Project.IssueID})
	if err != nil {
		return launchAnswer{}, err
	}
	if json.Unmarshal(raw, &where) != nil || where.Repo == "" || where.WorkspaceID == "" {
		if where.Reason == "" {
			where.Reason = "连廊插件没有给出这个 Issue 的仓库和工作区"
		}
		return launchAnswer{Reason: where.Reason}, nil
	}
	// The repository is known now: the member's bot takes only its own.
	if bot != "" {
		if why := o.mayTake(bot, where.Repo); why != "" {
			return launchAnswer{Reason: why}, nil
		}
	}
	project := alcove.CodeDeliveryProject{ProjectID: q.Project.ProjectID, IssueID: q.Project.IssueID, Generation: q.Project.Generation,
		Repo: where.Repo, TicketID: q.TicketID, TaskID: q.TaskID}
	brief := briefOf(q)
	card, err := o.p.bots.ah.CardsCreate(ctx, "org:index", alcove.CardDraft{Title: q.Title, Body: brief, Assignee: owner, Project: &project})
	if err != nil {
		return launchAnswer{Reason: "没能把 Issue 交给" + o.label(owner) + "：" + err.Error()}, nil
	}
	title := q.Title
	if len([]rune(title)) > 120 {
		title = string([]rune(title)[:120])
	}
	t := &orgCodeTask{Bot: bot, TaskID: q.TaskID, TicketID: q.TicketID, CardID: card.ID, Project: project, Title: title, Brief: brief, At: time.Now().UTC()}
	o.mu.Lock()
	o.st.Tasks[q.TaskID] = t
	err = o.saveLocked()
	o.mu.Unlock()
	if err != nil {
		return launchAnswer{}, fmt.Errorf("storing the task: %w", err)
	}
	return o.handoff(h, t)
}

// handoff adopts t's card and queues its coding task's start (both once by
// their ids), then marks t launched.
func (o *orgCode) handoff(h *host.Host, t *orgCodeTask) (launchAnswer, error) {
	if err := h.CardAdopted(t.CardID); err != nil {
		return launchAnswer{}, err
	}
	if err := h.QueueCode(host.CodeCall{ID: "start:" + t.CardID, Method: "code.start", Params: startParams(t)}); err != nil {
		return launchAnswer{}, err
	}
	if err := o.launched(t); err != nil {
		return launchAnswer{}, fmt.Errorf("storing the task: %w", err)
	}
	return launchAnswer{Accepted: true}, nil
}

func (o *orgCode) launched(t *orgCodeTask) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if t.Launched {
		return nil
	}
	t.Launched = true
	return o.saveLocked()
}

// startParams is the coding task's code.start for t's card: no start gate
// of its own, the Ticket's 待确认 was started by the person.
func startParams(t *orgCodeTask) map[string]any {
	p := t.Project
	issue := map[string]any{"projectId": p.ProjectID, "issueId": p.IssueID, "repo": p.Repo, "ticketId": t.TicketID}
	if p.Generation > 0 {
		issue["generation"] = p.Generation
	}
	return map[string]any{"goal": t.Brief, "title": t.Title, "direct": true, "actor": map[string]string{"source": "org", "id": t.TicketID},
		"cardId": t.CardID, "issue": issue}
}

// resume has the coding task of an Issue's card go on (code.resume) after
// the card left its bot and came back: Alcove restarted, lost the card's
// hand on this device and placed it again, while the host's stop of the
// card (CardStopped) had stopped the task. back: only for a card that came
// back (its round above 1); a sidecar starting asks for every card its bots
// hold (heal). Never for an Issue the organisation stopped or whose card
// showed an end, nor a card its bot no longer holds (cancelled on the
// board); the engine itself goes on only with a task the host's stop of the
// card ended, starts one for a card that never had one, and leaves the
// others. Once per adoption of the card.
func (o *orgCode) resume(cardID string, back bool) error {
	if o == nil {
		return nil
	}
	o.mu.Lock()
	var t *orgCodeTask
	for _, x := range o.st.Tasks {
		if x.CardID == cardID {
			t = x
		}
	}
	if t == nil || t.Stopped || cardEnded(t.Last) {
		o.mu.Unlock()
		return nil
	}
	bot := t.botOf()
	o.mu.Unlock()
	h := o.p.bots.host(bot)
	if h == nil {
		return nil
	}
	at, round, ok := h.AdoptedCard(cardID)
	if !ok || back && round < 2 {
		return nil
	}
	if err := h.QueueCode(host.CodeCall{ID: fmt.Sprintf("resume:%s:%d", cardID, at.UnixNano()), Method: "code.resume", Params: startParams(t)}); err != nil {
		return err
	}
	return o.launched(t)
}

// heal, as bot's host starts, first reports the Issues whose card ended on
// the host's side while no sidecar heard of it (settle), then asks that the
// coding task of each Issue card the bot still holds go on: one whose card
// came back while a sidecar without code.resume ran (2026-12-18) is stuck
// otherwise; the engine leaves a task that runs as it is. Off the caller's
// goroutine: settle asks Alcove's board.
func (o *orgCode) heal(bot string) {
	if o == nil {
		return
	}
	go func() {
		o.settle(bot)
		o.mu.Lock()
		var cards []string
		for _, t := range o.st.Tasks {
			if t.botOf() == bot {
				cards = append(cards, t.CardID)
			}
		}
		o.mu.Unlock()
		for _, id := range cards {
			if err := o.resume(id, false); err != nil {
				o.p.bots.ah.Log("warn", fmt.Sprintf("org code: card %s: resuming its coding task: %v", id, err))
			}
		}
	}()
}

// cardStopped is the host's stop of a card (onCardStopped). For an Issue's
// card it stopped the coding task by card, which then never reports what
// became of the card (HOST-INTERFACE code.stop): Alcove stops a card it
// places again (a restart lost its hand; it comes back, resume) as it stops
// one the member cancelled. The board says which, asked once this answer
// went back (settle).
func (o *orgCode) cardStopped(cardID string) {
	if o == nil {
		return
	}
	o.mu.Lock()
	bot := ""
	for _, t := range o.st.Tasks {
		if t.CardID == cardID {
			bot = t.botOf()
		}
	}
	o.mu.Unlock()
	if bot != "" {
		go o.settle(bot)
	}
}

// settle reports, once, the end of each Issue of bot ("" for every bot's)
// whose card ended on the host's side (hostEnd) while its coding task did
// not say so, as the failed event a cancelled card gives (cardSynced): the
// Ticket ends instead of staying under way. An Issue the organisation
// stopped is not reported back to it. A card that ended there while its bot
// still holds it (the bot was not running when it ended, or Alcove never
// told it) is stopped there too, so its coding task stops.
func (o *orgCode) settle(bot string) {
	if o == nil || !o.p.bots.enabled() {
		return
	}
	type open struct {
		card     string
		reported bool // its end went to the Ticket already
	}
	o.mu.Lock()
	byBot := map[string][]open{}
	for _, t := range o.st.Tasks {
		b := t.botOf()
		if t.Stopped || bot != "" && b != bot || cardEnded(t.Last) && !cancelledEnd(t.Last) {
			continue
		}
		byBot[b] = append(byBot[b], open{t.CardID, cardEnded(t.Last)})
	}
	o.mu.Unlock()
	for b, cards := range byBot {
		h := o.p.bots.host(b)
		// Of those reported, only a card its bot still holds needs the board.
		cards = slices.DeleteFunc(cards, func(x open) bool { return x.reported && (h == nil || !h.HoldsCard(x.card)) })
		if len(cards) == 0 {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		list, err := o.p.bots.ah.CardsList(ctx, b)
		cancel()
		if err != nil {
			o.p.bots.ah.Log("warn", fmt.Sprintf("org code: checking %s's Issue cards on the board: %v", b, err))
			continue
		}
		for _, c := range list {
			i := slices.IndexFunc(cards, func(x open) bool { return x.card == c.ID })
			if i < 0 {
				continue
			}
			held := h != nil && h.HoldsCard(c.ID)
			why := o.hostEnd(c, held, b)
			if why == "" {
				continue
			}
			if !cards[i].reported {
				o.ended(c.ID, why)
			}
			if held {
				if err := h.CardStopped(c.ID, why); err != nil {
					o.p.bots.ah.Log("warn", fmt.Sprintf("org code: card %s ended on the board; stopping it: %v", c.ID, err))
				}
			}
		}
	}
}

// hostEnd is why an Issue's card ended on the host's side, "" while it has
// not: the member cancelled it on the board (or removed its bot, which
// cancels the bot's cards), which nothing brings back; or it failed or was
// done while its bot no longer holds it, so no report of its coding task
// can change it. A card that failed while its bot holds it is the bot's to
// report: its executors' hand ended, the coding task waits on the member
// and says so. A card waiting (on the organisation's review, too) has not
// ended.
func (o *orgCode) hostEnd(c alcove.BoardCard, held bool, bot string) string {
	switch {
	case c.State == "cancelled":
		return "成员在 Alcove 里取消了" + o.label(bot) + "的这张卡片（或删掉了这个 bot），编码任务已停，不再做这个 Issue"
	case (c.State == "failed" || c.State == "done") && !held:
		return o.label(bot) + "的这张卡片在成员的 Alcove 里已经结束（" + c.State + "），编码任务不会再接着做这个 Issue"
	}
	return ""
}

// ended reports the end of the Issue of a card that ended on the host's
// side, once: the event a cancelled card gives (cardSynced), kept before it
// is sent. Not for an Issue the organisation stopped or whose end went out.
func (o *orgCode) ended(cardID, why string) {
	o.mu.Lock()
	var t *orgCodeTask
	for _, x := range o.st.Tasks {
		if x.CardID == cardID {
			t = x
		}
	}
	if t == nil || t.Stopped || cardEnded(t.Last) {
		o.mu.Unlock()
		return
	}
	t.Last = "cancelled\x00" + why + "\x00"
	t.Reports++
	t.Outbox = append(t.Outbox, map[string]any{"id": t.TaskID + ":end", "kind": "failed", "reason": why})
	if err := o.saveLocked(); err != nil {
		o.p.bots.ah.Log("warn", fmt.Sprintf("org code: card %s: storing its end: %v", cardID, err))
	}
	o.mu.Unlock()
	o.flush()
}

// cancelledEnd reports whether the card state reported last
// (orgCodeTask.Last) is a cancelled card's: its end went to the Ticket, and
// nothing the card shows after it counts.
func cancelledEnd(last string) bool {
	return strings.HasPrefix(last, "cancelled\x00")
}

// cardEnded reports whether a card state reported (orgCodeTask.Last) is an
// end: the coding task delivered, refused or ended without delivering.
func cardEnded(last string) bool {
	switch state, _, _ := strings.Cut(last, "\x00"); state {
	case "done", "failed", "cancelled":
		return true
	}
	return false
}

// briefOf is what the coding task is asked to do: the Ticket's assignment
// and the Issue's own text, out of the launch prompt.
func briefOf(q projectLaunch) string {
	var p struct {
		Title      string `json:"title"`
		Assignment string `json:"assignment"`
		Trigger    any    `json:"trigger"`
	}
	text := q.Prompt
	if json.Unmarshal([]byte(q.Prompt), &p) == nil {
		parts := []string{}
		if p.Assignment != "" {
			parts = append(parts, p.Assignment)
		}
		if p.Trigger != nil {
			if b, err := json.Marshal(p.Trigger); err == nil {
				parts = append(parts, "Issue：\n"+string(b))
			}
		}
		if len(parts) > 0 {
			text = strings.Join(parts, "\n\n")
		}
	}
	if strings.TrimSpace(text) == "" {
		text = q.Title
	}
	if r := []rune(text); len(r) > 3900 {
		text = string(r[:3900])
	}
	return text
}

func (o *orgCode) stop(t *orgCodeTask, reason string) error {
	if reason == "" {
		reason = "组织的 Index 停了这个任务"
	}
	o.mu.Lock()
	t.Stopped = true
	o.saveLocked()
	o.mu.Unlock()
	h := o.p.bots.host(t.botOf())
	if h == nil {
		return nil
	}
	return h.QueueCode(host.CodeCall{ID: "stop:" + t.CardID, Method: "code.stop", Params: map[string]any{"cardId": t.CardID, "reason": reason, "by": "org"}})
}

// cardSynced turns a state the coding task showed on its card into the
// Ticket's task event: handed back with the branch (ready, the code
// deliverable), waiting on the person (a question), or ended badly.
func (o *orgCode) cardSynced(s host.CardSync) {
	if o == nil {
		return
	}
	o.mu.Lock()
	var t *orgCodeTask
	for _, x := range o.st.Tasks {
		if x.CardID == s.ID {
			t = x
		}
	}
	// A cancelled card's end went to the Ticket once (here or settle): a
	// coding task that still runs (its bot was away when the card ended)
	// reports nothing more.
	if t == nil || t.Stopped || cancelledEnd(t.Last) {
		o.mu.Unlock()
		return
	}
	link := ""
	if s.Deliverable != nil {
		link = s.Deliverable.URL
	}
	key := s.State + "\x00" + s.Question + "\x00" + link
	// The coding task's remark while it works (it went on after the card
	// came back): the Ticket's progress, which also ends its wait on a
	// question the card no longer asks.
	live := s.Note != "" && (s.State == "running" || s.State == "planning")
	if key == t.Last && !live {
		o.mu.Unlock()
		return
	}
	n := t.Reports + 1
	var ev map[string]any
	switch {
	case live:
		ev = map[string]any{"id": fmt.Sprintf("%s:p%d", t.TaskID, n), "kind": "report", "text": s.Note, "final": false, "state": "progress"}
	case s.State == "waiting" && link != "":
		// The pull request the member's cloister plugin opened, or, when it
		// could not, the branch's compare page.
		deliverable := map[string]any{"kind": "code", "repo": t.Project.Repo, "branch": deliveredBranch(link, t.Project), "url": link}
		if pr := pullNumber(link); pr > 0 {
			deliverable["pr"] = pr
		}
		ev = map[string]any{"id": fmt.Sprintf("%s:r%d", t.TaskID, n), "kind": "report", "text": s.Question, "final": true, "state": "ready",
			"deliverable": deliverable}
	case s.State == "waiting" && s.Question != "":
		ev = map[string]any{"id": fmt.Sprintf("%s:q%d", t.TaskID, n), "kind": "report", "text": s.Question, "final": false, "state": "waiting",
			"question": s.Question}
	case s.State == "failed":
		// The coding task never got going: the host refused its launch (a
		// fetch without the member's credential, no repository). A card says
		// failed only for a task that ended refused (daily-tools cardView),
		// and the coding table ends a task on refused only at intake
		// (code-stages.ts); a push or commit refused later holds the task
		// (waiting) instead. The Ticket is blocked on the person, not failed:
		// a failed report would hand the Issue back unassigned (Cloister SPEC
		// 3.7), while the member only has to fix what the reason says and
		// retry.
		reason := withoutUserinfo(s.Question)
		if reason == "" {
			reason = o.label(t.botOf()) + "没能开始这个编码任务，宿主没有说原因"
		}
		ev = map[string]any{"id": t.TaskID + ":end", "kind": "report", "text": reason, "final": false, "state": "blocked"}
	case s.State == "cancelled":
		reason := s.Question
		if reason == "" {
			reason = o.label(t.botOf()) + "的任务结束了，没有交付"
		}
		ev = map[string]any{"id": t.TaskID + ":end", "kind": "failed", "reason": reason}
	}
	// Kept before it is sent: the card's state is reported once, and an
	// event the Index could not take (its link down) waits in the outbox.
	t.Last = key
	if ev != nil {
		t.Reports++
		t.Outbox = append(t.Outbox, ev)
	}
	if err := o.saveLocked(); err != nil {
		o.p.bots.ah.Log("warn", fmt.Sprintf("org code: card %s: storing its report: %v", s.ID, err))
	}
	o.mu.Unlock()
	if ev != nil {
		o.flush()
	}
}

// holds reports whether the member's bot still has an Issue of the
// organisation under way here: not stopped, its card not ended. Its host
// keeps the coding delivery while it does, so a review's rework still
// reaches the same card after the organisation stopped members' bots
// taking new Issues.
func (o *orgCode) holds(bot string) bool {
	if o == nil || bot == "" {
		return false
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	for _, t := range o.st.Tasks {
		if t.Bot != bot || t.Stopped {
			continue
		}
		if !cardEnded(t.Last) {
			return true
		}
	}
	return false
}

// isOrgIssueCard reports whether a card assigned here is an organisation
// Issue's (its work is started by orgCode, not by the bot thinking about
// it), org:code's or a member's bot's: only orgCode makes cards with a
// Project.
func isOrgIssueCard(c alcove.BoardCard) bool {
	return c.Project != nil
}

// urlUserinfo is the user and password part of a URL in a text.
var urlUserinfo = regexp.MustCompile(`(?i)\b([a-z][a-z0-9+.-]*://)[^\s/@'"]+@`)

// withoutUserinfo takes every URL's user and password out of text: a
// host's git error may quote a remote, and the reason goes to the
// organisation's board.
func withoutUserinfo(text string) string {
	return urlUserinfo.ReplaceAllString(text, "${1}***@")
}

// deliveredBranch is the branch an Issue's delivery link is of: a compare
// page's head, or, for its pull request, the Issue's generation branch,
// named as Cloister names it (issue-<id>, issue-<id>-g<N> from the second
// dispatch on).
func deliveredBranch(link string, p alcove.CodeDeliveryProject) string {
	if b := branchOfCompare(link); b != "" {
		return b
	}
	if p.Generation > 1 {
		return fmt.Sprintf("issue-%s-g%d", p.IssueID, p.Generation)
	}
	return "issue-" + p.IssueID
}

// pullLink is a pull request's page (…/pulls/<n> on Gitea).
var pullLink = regexp.MustCompile(`/pulls?/(\d+)/?$`)

// pullNumber is the number of a pull request's page, 0 for another link.
func pullNumber(link string) int {
	m := pullLink.FindStringSubmatch(link)
	if m == nil {
		return 0
	}
	n, _ := strconv.Atoi(m[1])
	return n
}

// branchOfCompare is the head branch of a compare page (…/compare/base...head).
func branchOfCompare(link string) string {
	_, head, ok := strings.Cut(link, "...")
	if !ok {
		return ""
	}
	if b, err := url.PathUnescape(head); err == nil {
		return b
	}
	return head
}

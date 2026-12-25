package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	alcove "github.com/yiyiSmallti/precinct-dovetail/sdk/alcove-plugin-go"

	"github.com/yiyiSmallti/precinct-dovetail/plugins/alcove/daily/internal/host"
)

// bots runs a host.Host for every bot whose home is this device (ADR 0012),
// each in the bot's folder with an engine of its own, and routes the board's
// cards to them. Cards for "index" go to the personal bot.
type bots struct {
	ah    *alcove.Host
	index *host.Host
	// config builds a bot's host config: endpoint, launch, tasks; the rest
	// is set here.
	config func(info alcove.BotInfo) (host.Config, func(), error)

	// sync serializes applying lists; mu guards running.
	sync    sync.Mutex
	changed bool // a list from onBotsChanged was applied
	mu      sync.Mutex
	running map[string]*botHost
	// list is the last list, read without a lock by the hosts' Contacts
	// (called under their own locks).
	list atomic.Pointer[[]alcove.BotInfo]
	// synced sees each card state Alcove took (the organisation Issues'
	// cards go on to the organisation's Index, orgcode.go).
	synced func(host.CardSync)
	// holding reports whether a member's bot has an organisation Issue
	// under way here (orgCode.holds).
	holding func(id string) bool
	// started sees each bot whose host started (orgCode.heal).
	started func(id string)
}

type botHost struct {
	h   *host.Host
	dir string
	// issues is codesIssues of the info it started with: its host's
	// coding delivery and briefs depend on it, so a change restarts it.
	issues  bool
	skills  string // the copies its workers read (Config.SkillsOut)
	gone    bool   // the bot itself was removed
	cleanup func()
}

func (b *bots) init(ah *alcove.Host, config func(info alcove.BotInfo) (host.Config, func(), error)) {
	b.ah, b.config, b.running = ah, config, map[string]*botHost{}
}

func (b *bots) enabled() bool { return b.ah != nil }

// load applies bots.list once after the handshake, unless an onBotsChanged
// came first.
func (b *bots) load() {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	list, err := b.ah.BotsList(ctx)
	if err != nil {
		b.ah.Log("warn", fmt.Sprintf("bots.list: %v", err))
		return
	}
	b.apply(list, false)
}

// apply starts the bots new in list, gives the others their new persona,
// and closes those no longer in it.
func (b *bots) apply(list []alcove.BotInfo, notified bool) {
	b.sync.Lock()
	defer b.sync.Unlock()
	if !notified && b.changed {
		return
	}
	b.changed = b.changed || notified
	cp := slices.Clone(list)
	b.list.Store(&cp)
	want := map[string]alcove.BotInfo{}
	for _, info := range list {
		// Index has no folder; a bot without one cannot run here.
		if info.ID == "" || info.ID == "index" || info.Dir == "" || !filepath.IsAbs(info.Dir) {
			continue
		}
		want[info.ID] = info
	}
	b.mu.Lock()
	var stop []*botHost
	for id, r := range b.running {
		if info, ok := want[id]; !ok || filepath.Clean(info.Dir) != r.dir || b.codesIssues(info) != r.issues {
			stop = append(stop, r)
			delete(b.running, id)
			r.gone = !ok
		}
	}
	b.mu.Unlock()
	for _, r := range stop {
		r.close()
		if r.gone && r.skills != "" {
			os.RemoveAll(r.skills)
		}
	}
	for id, info := range want {
		b.mu.Lock()
		r := b.running[id]
		b.mu.Unlock()
		if r != nil {
			r.h.SetBotPersona(info.Persona)
			// The list is the sidecar's already (b.list): a change of this
			// bot's rooms reaches its engine with its next turn.
			r.h.SetRooms()
			continue
		}
		r, err := b.start(info)
		if err != nil {
			b.ah.Log("error", fmt.Sprintf("starting bot %s: %v", id, err))
			continue
		}
		b.mu.Lock()
		b.running[id] = r
		b.mu.Unlock()
		if b.started != nil {
			b.started(id)
		}
	}
}

func (b *bots) start(info alcove.BotInfo) (*botHost, error) {
	cfg, cleanup, err := b.config(info)
	if err != nil {
		return nil, err
	}
	id := info.ID
	cfg.FixedPersona, cfg.Persona, cfg.BotID = true, info.Persona, id
	cfg.Post = func(ctx context.Context, it host.Item) error { return b.ah.BotsPost(ctx, id, inboxItem(it)) }
	cfg.UpdateCard = b.updateCard
	// The organisation's bots (ADR 0012 design 8) hand no cards to the
	// person's bots, and run no tasks in the person's workspaces.
	if !info.Org {
		cfg.Contacts = b.contactsFor(id)
		cfg.CreateCard = b.createCard("bot:" + id)
		cfg.AdoptCard = b.adoptCard("bot:" + id)
		cfg.CardCheck = b.checkCard("bot:" + id)
		// The groups it works in (T19), where its main Session may hand part
		// of a card's work to a peer; the organisation's bots and Index have
		// none, so their engines never see for_card and wait.
		cfg.Rooms = b.roomsFor(id)
	}
	if slices.Contains(info.Tools, "bot_make") {
		cfg.MakeBot = func(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
			return b.ah.BotsMake(ctx, id, raw)
		}
	}
	h, err := host.New(cfg)
	if err != nil {
		cfg.Listener.Close()
		cleanup()
		return nil, err
	}
	h.Start()
	return &botHost{h: h, dir: filepath.Clean(info.Dir), issues: b.codesIssues(info), skills: cfg.SkillsOut, cleanup: cleanup}, nil
}

func (r *botHost) close() {
	r.h.Close()
	r.cleanup()
}

func (b *bots) closeAll() {
	b.mu.Lock()
	all := b.running
	b.running = map[string]*botHost{}
	b.mu.Unlock()
	for _, r := range all {
		r.close()
	}
}

// hosts are the bots' hosts running now.
func (b *bots) hosts() []*host.Host {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]*host.Host, 0, len(b.running))
	for _, r := range b.running {
		out = append(out, r.h)
	}
	return out
}

// byID are the bots' hosts running now, by bot id.
func (b *bots) byID() map[string]*host.Host {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make(map[string]*host.Host, len(b.running))
	for id, r := range b.running {
		out[id] = r.h
	}
	return out
}

// host is the host of a card's assignee: "index" is the personal bot's.
func (b *bots) host(id string) *host.Host {
	if id == "index" {
		return b.index
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if r := b.running[id]; r != nil {
		return r.h
	}
	return nil
}

// listed reports whether Alcove's bot list has id: the host may still be
// starting, an executor of it is offered all the same.
func (b *bots) listed(id string) bool {
	list := b.list.Load()
	if list == nil {
		return false
	}
	for _, info := range *list {
		if info.ID == id {
			return true
		}
	}
	return false
}

// info is the bot's entry in Alcove's last list.
func (b *bots) info(id string) (alcove.BotInfo, bool) {
	if list := b.list.Load(); list != nil {
		for _, info := range *list {
			if info.ID == id {
				return info, true
			}
		}
	}
	return alcove.BotInfo{}, false
}

// issueBots are the member's bots Alcove lists with repositories whose
// organisation code Issues they may take (OrgIssueRepos), in its order.
func (b *bots) issueBots() []alcove.BotInfo {
	var out []alcove.BotInfo
	if list := b.list.Load(); list != nil {
		for _, info := range *list {
			if takesIssues(info) {
				out = append(out, info)
			}
		}
	}
	return out
}

// takesIssues reports whether a bot may take the organisation's code
// Issues: one of the member's own with repositories (Alcove sends them only
// while the organisation's policy allows it).
func takesIssues(info alcove.BotInfo) bool {
	return !info.Org && info.ID != "" && len(info.OrgIssueRepos) > 0
}

// codesIssues reports whether a bot's host runs organisation Issues: it
// may take them, or still has one under way (the policy turned off since).
func (b *bots) codesIssues(info alcove.BotInfo) bool {
	return takesIssues(info) || !info.Org && b.holding != nil && b.holding(info.ID)
}

// botName is what the person calls a bot.
func botName(info alcove.BotInfo) string {
	if info.Name != "" {
		return info.Name
	}
	return info.ID
}

// hands is the bot's hands.executors; empty leaves it every ready runtime.
func (b *bots) hands(id string) []string {
	info, _ := b.info(id)
	return info.Executors
}

// botExecutors narrows the device's ready executors to a bot's
// hands.executors, in the bot's order. A kind matches an executor's id
// exactly: ids are the runtimes' registered kinds, a native mode included
// ("codex" and "codex-native" are two), as Alcove keys hands.executors.
// No list keeps them all; a list none of which is ready gives none.
func botExecutors(list []host.ExecutorInfo, hands []string) []host.ExecutorInfo {
	if len(hands) == 0 {
		return list
	}
	out := []host.ExecutorInfo{}
	for _, k := range hands {
		for _, e := range list {
			if e.ID == k {
				out = append(out, e)
				break
			}
		}
	}
	return out
}

// executorsOf is a bot's Config.Executors: the device's, narrowed to its own.
func (b *bots) executorsOf(id string, all func(context.Context) ([]host.ExecutorInfo, error)) func(context.Context) ([]host.ExecutorInfo, error) {
	return func(ctx context.Context) ([]host.ExecutorInfo, error) {
		list, err := all(ctx)
		if err != nil {
			return nil, err
		}
		return botExecutors(list, b.hands(id)), nil
	}
}

// startTaskOf is a bot's Config.StartTask: a task on an executor off its
// list is refused, one naming none runs on the first of its own that is
// ready, not on Alcove's default. A bot without a list starts as before.
func (b *bots) startTaskOf(id string, start func(context.Context, host.TaskRequest) (host.TaskStart, error),
	all func(context.Context) ([]host.ExecutorInfo, error)) func(context.Context, host.TaskRequest) (host.TaskStart, error) {
	return func(ctx context.Context, req host.TaskRequest) (host.TaskStart, error) {
		info, _ := b.info(id)
		if len(info.Executors) == 0 {
			return start(ctx, req)
		}
		var ready []host.ExecutorInfo
		if req.Executor == "" && req.CardID == "" {
			list, err := all(ctx)
			if err != nil {
				return host.TaskStart{}, err
			}
			ready = botExecutors(list, info.Executors)
		}
		req, why := fitBotTask(req, info, ready)
		if why != "" {
			return host.TaskStart{Reason: why}, nil
		}
		return start(ctx, req)
	}
}

// fitBotTask checks req against a bot with hands.executors, ready being
// those of them ready here: the refusal's reason names what it may use. A
// card's coding task without an executor is Alcove's to place (it picks
// from the same list, on the card's device).
func fitBotTask(req host.TaskRequest, info alcove.BotInfo, ready []host.ExecutorInfo) (host.TaskRequest, string) {
	name := info.Name
	if name == "" {
		name = info.ID
	}
	allowed := strings.Join(info.Executors, "、")
	switch {
	case req.Executor != "":
		if !slices.Contains(info.Executors, req.Executor) {
			return req, fmt.Sprintf("「%s」不能用执行者 %s，只能用：%s", name, req.Executor, allowed)
		}
	case req.CardID != "":
	case len(ready) == 0:
		return req, fmt.Sprintf("「%s」能用的执行者（%s）在这台设备上都没有就绪，任务没有开始。请在运行时设置里启用其中一个，或在它的设定「可交给」里换一个运行时", name, allowed)
	default:
		req.Executor = ready[0].ID
	}
	return req, ""
}

// withCard is the host holding a card now, the personal bot's included: one
// it was taken from (reassigned away, cancelled) no longer holds it.
func (b *bots) withCard(id string) *host.Host {
	for _, h := range append(b.hosts(), b.index) {
		if h != nil && h.HoldsCard(id) {
			return h
		}
	}
	return nil
}

// contactsFor lists the bots self ("" for Index) may hand cards to: every
// other one for Index, those in its permissions.assign for a bot.
func (b *bots) contactsFor(self string) func() []host.Contact {
	return func() []host.Contact {
		list := b.list.Load()
		if list == nil {
			return nil
		}
		var allowed []string
		if self != "" {
			for _, info := range *list {
				if info.ID == self {
					allowed = info.Permissions.Assign
				}
			}
		}
		var out []host.Contact
		for _, info := range *list {
			if info.ID == self || info.Org || (self != "" && !slices.Contains(allowed, info.ID)) {
				continue
			}
			out = append(out, host.Contact{ID: info.ID, Name: info.Name, Signature: info.Signature})
		}
		return out
	}
}

// roomsFor lists the groups self works in as Alcove last listed them
// (BotInfo.Rooms), read without a lock by the host's hello (called under
// the host's own lock). Empty from an Alcove without rooms: as before.
func (b *bots) roomsFor(self string) func() []host.Room {
	return func() []host.Room {
		info, _ := b.info(self)
		return b.roomsOf(info)
	}
}

// roomsOf is a bot's rooms as the host states them to the engine.
func (b *bots) roomsOf(info alcove.BotInfo) []host.Room {
	out := make([]host.Room, 0, len(info.Rooms))
	for _, r := range info.Rooms {
		names := map[string]string{}
		for _, id := range r.Peers {
			if peer, ok := b.info(id); ok {
				names[id] = peer.Name
			}
		}
		out = append(out, host.Room{Names: names, RoomID: r.RoomID, Name: r.Name, Goal: r.Goal, Paused: r.Paused, Members: r.Members, Peers: r.Peers, HasIndex: r.HasIndex})
	}
	return out
}

// createCard is the engine's card.create for the bot `by`. for and blocks
// go through as they came (T19; an older Alcove ignores or refuses them),
// and the answer is cards.create's result whole: the card, and reused when
// the group already had the same unfinished card.
func (b *bots) createCard(by string) func(context.Context, host.CardDraft) (json.RawMessage, error) {
	return func(ctx context.Context, d host.CardDraft) (json.RawMessage, error) {
		return b.ah.CardsCreateResult(ctx, by, alcove.CardDraft{Title: d.Title, Body: d.Body, Assignee: d.Assignee, ParentID: d.Parent,
			WorkspaceID: d.Workspace, DoneMeans: d.DoneMeans, UserWords: d.UserWords, Needs: d.Needs, For: d.For, Blocks: d.Blocks})
	}
}

// adoptCard registers a Ticket Index opened directly for an executor as a
// board card (cards.adopt). Old Alcove answers method-not-found/unsupported
// and the host falls back to the task panel.
func (b *bots) adoptCard(by string) func(context.Context, host.CardAdopt) (json.RawMessage, error) {
	return func(ctx context.Context, a host.CardAdopt) (json.RawMessage, error) {
		card, err := b.ah.CardsAdopt(ctx, alcove.CardAdopt{By: by, Key: a.Key, Title: a.Title, Body: a.Body,
			DoneMeans: a.DoneMeans, UserWords: a.UserWords, WorkspaceID: a.WorkspaceID, Executor: a.Executor})
		if err != nil {
			return nil, err
		}
		return json.Marshal(map[string]any{"card": card})
	}
}

// checkCard forwards card.check for a card that is not adopted here to
// Alcove's cards.check, with by filled from the host's current bot.
func (b *bots) checkCard(by string) func(context.Context, string, host.CardCheck) (json.RawMessage, error) {
	return func(ctx context.Context, callBy string, c host.CardCheck) (json.RawMessage, error) {
		if callBy == "" {
			callBy = by
		}
		return b.ah.CardsCheck(ctx, alcove.CardCheck{ID: c.ID, By: callBy, Verdict: c.Verdict, Note: c.Note})
	}
}

// listWorkspaces and createWorkspace are Index's workspace.list and
// workspace.create: the person's projects, a card's task runs in one.
func (b *bots) listWorkspaces(ctx context.Context) (json.RawMessage, error) {
	ws, err := b.ah.WorkspaceList(ctx)
	if err != nil {
		return nil, err
	}
	out := []alcove.Workspace{}
	for _, w := range ws {
		if w.Owner == "" || w.Owner == "personal" {
			out = append(out, w)
		}
	}
	return json.Marshal(out)
}

func (b *bots) createWorkspace(ctx context.Context, name, dir string) (json.RawMessage, error) {
	w, err := b.ah.WorkspaceCreate(ctx, name, dir)
	if err != nil {
		return nil, err
	}
	return json.Marshal(w)
}

func (b *bots) updateCard(ctx context.Context, s host.CardSync) error {
	u := alcove.CardUpdate{ID: s.ID, State: s.State, Question: &s.Question, Note: s.Note, Review: &s.Review}
	if d := s.Deliverable; d != nil {
		u.Deliverable = &alcove.PanelDeliverable{Kind: d.Kind, Summary: d.Summary, URL: d.URL}
	}
	_, err := b.ah.CardsUpdate(ctx, u)
	if err == nil && b.synced != nil {
		b.synced(s)
	}
	return err
}

// The bots capability's callbacks (alcove.BotsHandler).

func (p *plugin) OnBotsChanged(list []alcove.BotInfo) {
	if p.bots.enabled() {
		p.bots.apply(list, true)
		p.refreshExecutors()
	}
}

// refreshExecutors tells the engines their executors again: org:code came
// or went, or a bot's hands.executors changed.
func (p *plugin) refreshExecutors() {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	res, err := p.bots.ah.RuntimeProviders(ctx)
	if err != nil {
		return
	}
	p.OnProvidersChanged(res)
}

func (p *plugin) OnBotInput(ctx context.Context, in alcove.BotInput) error {
	h := p.bots.host(in.Bot)
	if h == nil {
		return fmt.Errorf("bot %q is not running here", in.Bot)
	}
	if title, body, ok := issueCommand(in.Text); ok {
		p.chatIssue(in.Bot+"/"+in.ID, title, body, func(ctx context.Context, it alcove.InboxItem) error { return p.bots.ah.BotsPost(ctx, in.Bot, it) })
		return nil
	}
	ts, _ := time.Parse(time.RFC3339Nano, in.TS)
	return h.Input(in.ID, in.Text, ts)
}

func (p *plugin) OnCardAssigned(ctx context.Context, card alcove.BoardCard) error {
	h := p.bots.host(card.Assignee)
	if h == nil {
		return fmt.Errorf("card %s: bot %q is not running here", card.ID, card.Assignee)
	}
	// An organisation Issue's card: the daily plugin started its coding
	// task itself (orgcode.go); the bot holds it without a turn about it.
	// One that comes back after it was taken away (an Alcove restart lost
	// its hand here and placed it again) has its coding task go on.
	if isOrgIssueCard(card) {
		if err := h.CardAdopted(card.ID); err != nil {
			return err
		}
		return p.orgCode.resume(card.ID, true)
	}
	return h.CardAssigned(card.ID, card.Title, card.Body, card.Origin)
}

// OnCardAnswer is the person's answer on a card, or (an ID starting "h-",
// T19) the host's own word that work the card handed to a peer's card came
// to an end: the host turns the latter into a Trigger that is not a person's
// (human:false, meta.cardResult), so the engine gives it to the card's Ticket
// as a fact and never as an authorization.
func (p *plugin) OnCardAnswer(ctx context.Context, a alcove.CardAnswer) error {
	h := p.bots.withCard(a.CardID)
	if h == nil {
		// An adopted card belongs to its Ticket, not to a Ticket Trigger here.
		h = p.bots.withAdoptedCard(a.CardID)
		if h == nil {
			return fmt.Errorf("card %s is not held here", a.CardID)
		}
		return h.AdoptedCardAnswer(a.CardID, a.ID, a.Text)
	}
	return h.CardAnswer(a.CardID, a.ID, a.Text)
}

// withAdoptedCard is the host holding an adopted card now.
func (b *bots) withAdoptedCard(id string) *host.Host {
	for _, h := range append(b.hosts(), b.index) {
		if h == nil {
			continue
		}
		if _, ok := h.AdoptedTicketOfCard(id); ok {
			return h
		}
	}
	return nil
}

// OnCardCheck turns a card acceptance request from Alcove into a Trigger for
// the reviewer bot's main Session (or this plugin's own review request for an
// adopted Ticket).
func (p *plugin) OnCardCheck(ctx context.Context, n alcove.CardCheckNotice) error {
	var h *host.Host
	if n.Bot == "index" {
		h = p.bots.host("index")
		if h == nil {
			h = p.h
		}
	} else {
		h = p.bots.host(n.Bot)
	}
	if h == nil {
		return fmt.Errorf("card %s: reviewer %q is not running here", n.CardID, n.Bot)
	}
	return h.CardAcceptanceRequest(host.CardCheckNotice{Bot: n.Bot, CardID: n.CardID, Round: n.Round, Title: n.Title,
		Body: n.Body, DoneMeans: n.DoneMeans, UserWords: n.UserWords, Note: n.Note, Deliverable: n.Deliverable, Checks: n.Checks})
}

func (p *plugin) OnCardStopped(ctx context.Context, s alcove.CardStopped) error {
	// A card never handed here has nothing to stop. The host names the bot
	// whose Ticket stops; while a card is on its way to a new bot the old
	// one and the new one may both hold it.
	h := p.bots.withCard(s.CardID)
	if s.Bot != "" {
		h = p.bots.host(s.Bot)
	}
	if h != nil {
		if err := h.CardStopped(s.CardID, s.Reason); err != nil {
			return err
		}
	}
	// An adopted Ticket's card: cancel its Ticket through the engine.
	if h == nil {
		if h = p.bots.withAdoptedCard(s.CardID); h != nil {
			h.StopAdoptedCard(s.CardID, s.Reason)
		}
	} else if _, ok := h.AdoptedTicketOfCard(s.CardID); ok {
		h.StopAdoptedCard(s.CardID, s.Reason)
	}
	// An organisation Issue's card may have ended for good (the member
	// cancelled it): its Ticket hears it, as the board says (orgcode.go).
	p.orgCode.cardStopped(s.CardID)
	return nil
}

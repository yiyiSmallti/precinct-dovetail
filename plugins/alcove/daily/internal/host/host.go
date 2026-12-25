// Package host is the host end of the daily-tools host interface v1, run by
// the Alcove daily sidecar: the thin, always-on part of the personal daily
// bot. It turns conversation input into Triggers, wakes the daily turn
// process when a
// Trigger needs it, hands Outbox messages to the conversation view, keeps
// the engine's schedules and fires them without the engine, and asks an idle
// engine to exit.
package host

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"sort"
	"strings"
	"sync"
	"time"
)

// Item is one entry for the conversation view (Alcove inbox.post).
type Item struct {
	ID      string
	Text    string
	TS      time.Time
	Title   string   // set for a card
	Actions []Button // a card when non-empty or Title is set
	Issue   *Issue   // the organisation's Issue it is about, if any
}

// Issue is the organisation's Issue an item or a panel task is about, and
// the step of it an item tells, when known (alcove.IssueRef).
type Issue struct {
	ID    string `json:"id"`
	Title string `json:"title,omitempty"`
	Step  string `json:"step,omitempty"`
}

// Button is one card action.
type Button struct {
	ID, Label, Style string
}

// Config wires the host to Alcove and the bot workspace.
type Config struct {
	// BotDir is the bot workspace: the engine's cwd and state directory.
	BotDir string
	// SkillsOut is where the skills go that a worker of this bot may read
	// (handSkills); "" hands out none.
	SkillsOut string
	// DataDir is Alcove's local data directory, containing managed CLI installs.
	DataDir string
	// IM is provided only for the personal bot.
	IM *IMTransport
	// Listener and Endpoint are where the engine dials (DAILY_TOOLS_HOST).
	Listener net.Listener
	Endpoint string
	// Launch runs the engine until exit or context cancellation.
	Launch func(ctx context.Context, env map[string]string) error
	Agents AgentHost
	// Post shows or updates an item in the conversation view (inbox.post).
	Post func(ctx context.Context, it Item) error
	// Log writes one line to the plugin log.
	Log func(level, msg string)
	// IdleAfter is how long the engine may sit without work before it is
	// asked to exit. Default 3 minutes.
	IdleAfter time.Duration
	// TidyIdle is how quiet things must be before the day's tidy (tidy.go).
	// Default 30 minutes.
	TidyIdle time.Duration
	// OrgListener and OrgEndpoint, when set, serve the org link (org.go)
	// for the cloister plugin.
	OrgListener net.Listener
	OrgEndpoint string
	// StartTask asks the person to run a task in a workspace of theirs
	// and returns their answer (Alcove task.start); PromptTask and
	// CancelTask reach the session it runs as. With StartTask nil the
	// host runs no local tasks.
	StartTask  func(ctx context.Context, req TaskRequest) (TaskStart, error)
	PromptTask func(ctx context.Context, workspace, session, text string) error
	CancelTask func(ctx context.Context, workspace, session string) error
	// Worktree passes the coding tasks' delivery methods to Alcove
	// (worktree.commit, worktree.publish, worktree.restore, pr.status; ADR
	// 0011); nil declares neither `code` nor `worktree`.
	Worktree func(ctx context.Context, method string, params json.RawMessage) (json.RawMessage, error)
	// IssuesOnly, with Worktree, is a member's bot whose only coding tasks
	// are the organisation's code Issues its plugin starts (QueueCode): the
	// engine is told `worktree` instead of `code`, so those tasks commit,
	// publish and read their pull request, and its main Session's code_task
	// answers for them (input, retry, stop, status) but starts none.
	IssuesOnly bool
	// BriefRules gives the bot's persona and skills (botRulesLocked) to the
	// executors of its coding tasks too, whose briefs otherwise go as the
	// engine wrote them: a member's bot doing the organisation's code
	// Issues has its own rules for them (its skills), the coding bot none.
	BriefRules bool
	// Changed is called with the settings pages' view after it changed.
	Changed func(View)
	// UpsertPanelTask and RemovePanelTask push and withdraw rows of
	// Alcove's task panel (tasks.upsert/remove, task_source); nil leaves
	// the panel out (ADR 0008).
	UpsertPanelTask func(ctx context.Context, t PanelTask) error
	RemovePanelTask func(ctx context.Context, id string) error
	// Executors answers host.hello's executor list: the runtimes Alcove
	// can start now (runtime.providers); nil means no list.
	Executors func(ctx context.Context) ([]ExecutorInfo, error)
	// Personal is Alcove's personal context and personal workspaces'
	// history; set for the personal bot only, it turns learning on
	// (learn.go).
	Personal PersonalContext
	// FixedPersona makes Persona the whole persona the engine gets, as for
	// a bot whose SOUL and baseline Alcove joins (ADR 0012): Soul is left
	// nil, and SetBotPersona changes it.
	FixedPersona bool
	Persona      string
	// Contacts are the bots the engine may hand cards to (host.hello
	// contacts). It is called under the host's lock.
	Contacts func() []Contact
	// Rooms are the groups this bot works in (host.hello rooms, then
	// rooms.changed; T19), nil for Index and for a sidecar on an Alcove
	// without rooms: the engine then never sees for_card and wait. It is
	// called under the host's lock; SetRooms hands the engine a change
	// while it runs.
	Rooms func() []Room
	// CreateCard puts a card on Alcove's board for the engine's card.create
	// (capability cards) and answers with the host's result whole ({ card },
	// and reused when the group already had the same unfinished card, T19);
	// nil leaves the capability out.
	CreateCard func(ctx context.Context, card CardDraft) (json.RawMessage, error)
	// ListWorkspaces and CreateWorkspace serve the engine's workspace.list
	// and workspace.create (capability workspaces): the person's projects,
	// which a card's task runs in. Both nil leave the capability out.
	ListWorkspaces  func(ctx context.Context) (json.RawMessage, error)
	CreateWorkspace func(ctx context.Context, name, dir string) (json.RawMessage, error)
	// MakeBot serves the engine's bot.make for the first-party 造 bot (ADR
	// 0012 design 7, capability botmaker); nil leaves the capability out.
	MakeBot func(ctx context.Context, raw json.RawMessage) (json.RawMessage, error)
	// ProjectCode, on the org host, takes the project task calls of the
	// tasks it runs itself (ADR 0011 C5: a code Issue handed to the coding
	// bot's organisation instance) before they go to the org link; forward
	// sends a call there. handled false sends the call on as before.
	ProjectCode func(ctx context.Context, method string, raw json.RawMessage, forward func(ctx context.Context, op string, params any) (json.RawMessage, error)) (handled bool, result any, err error)
	// IssueOwner, on the org host, names the bot that takes an organisation
	// Issue: the one its ticket's executor names, or, before there is a
	// ticket, the member's bot its repository pins (repo, as the engine
	// pins it). The Issue's notices (receipt, plan, outcome) show in that
	// bot's conversation through PostBot; ok false, or either nil, keeps
	// them in this one, where the organisation's Index answers for it.
	IssueOwner func(executor, repo string) (IssueOwner, bool)
	PostBot    func(ctx context.Context, bot string, it Item) error
	// UpdateCard reports a card's Ticket to the card (cards.update); with it
	// set a card's Ticket never goes to the task panel (cards.go).
	UpdateCard func(ctx context.Context, s CardSync) error
	// AdoptCard registers a Ticket Index opened directly for an executor as
	// a board card (cards.adopt, ADR 0012 addendum); nil, or a host that
	// answers method-not-found/unsupported, keeps the task panel.
	AdoptCard func(ctx context.Context, a CardAdopt) (json.RawMessage, error)
	// CardCheck forwards cards.check to Alcove for cards not adopted here
	// (onCardCheck verdicts); by is filled here from BotID, never the model.
	CardCheck func(ctx context.Context, by string, c CardCheck) (json.RawMessage, error)
	// BotID is the bot this host is the brain of (ADR 0012), "" for Index:
	// its coding tasks name it with their card, so Alcove runs them on the
	// device of the card's workspace (task.start cardId, bot).
	BotID string
	// Soul is the SOUL the bot speaks as (Alcove's personal.get): the
	// person's for the personal bot, the default with their name for the
	// org bot. SoulWriter, the personal bot's only, moves the old persona
	// into it and adds the speaking habits taken from cards; PersonalDir is
	// Alcove's personal folder, where the SOUL not chosen is kept. With
	// Soul nil the engine gets no persona.
	Soul        SoulSource
	SoulWriter  SoulWriter
	PersonalDir string
	// SoulAfter, the org bot's, holds its first SOUL read until the
	// personal bot moved the old persona (its name is the org bot's too).
	SoulAfter <-chan struct{}
	// Version is reported in host.hello.
	Version string
	// Now is the clock (tests).
	Now func() time.Time
}

// Host runs until Close.
type Host struct {
	cfg Config

	mu     sync.Mutex
	st     *state
	tokens map[string]time.Time // issued, unused launch tokens
	engine *session
	// openGates is each ticket's first open decision gate, whose options its
	// panel buttons answer (ADR 0016).
	openGates    map[string]TicketGate
	launchCancel context.CancelFunc
	launching    time.Time // zero when no launch is outstanding
	// wanted counts callers waiting for the engine to attach (a panel edit
	// while it was idle): the loop starts it for them.
	wanted    int
	failures  int       // consecutive launches that never attached
	notBefore time.Time // no launch before this (backoff)
	activity  time.Time
	idleAsked bool
	// Rows reported by this engine, retained while the sidecar runs.
	starting     map[string]string // task id → ticket id while its task.start is under way (tasks.go)
	treeWake     chan struct{}
	treeWaiting  map[string]bool   // asking tasks waiting for an earlier one of their Ticket tree (tasks.go)
	panelTickets map[string]string // ticket id → parent ticket id ("" for none), from ticket.changed
	// panelRows are the rows pushed to the panel, kept after the sweep took
	// a finished one off it (logical deletion, panel.go); sweeping is set
	// while a sweep's removals run.
	panelRows map[string]*panelRow
	sweeping  bool
	// route identifies the current model route generation
	// (org.primary, org.clear); rerouteAt paces the requests to exit.
	route     string
	rerouteAt time.Time
	posting   bool // a notice delivery is running
	// handingOver is set while org.replica.flush runs: a schedule this host
	// fired that the engine has not heard of then starts the engine too.
	handingOver  bool
	org          *orgSession
	orgToken     string
	closingTurns bool // an org.turn_done delivery is running
	// Bothost keeps these events until acknowledged by the org engine.
	projectUpdates    []orgProjectUpdate
	projectUpdatesAck int64
	// handed counts the requests the engine took; an engine.settled answer
	// is about the work it had when asked, and counts only if none came since.
	handed int
	// replyPendingAt is when the engine last went idle with replies left.
	replyPendingAt time.Time
	asking         map[string]context.CancelFunc // local tasks being asked about
	// taskOp serializes prompting task sessions with cancelling them, so a
	// follow-up in flight when a task is stopped is cancelled too.
	taskOp sync.Mutex
	// shareOp runs the writes and deletions of skills' personal-context
	// copies one at a time (learn.go).
	shareOp sync.Mutex
	// panelOp runs panel pushes and the sweep's removals one at a time, so
	// a row is never pushed from a stale record or removed under a newer
	// push (panel.go).
	panelOp sync.Mutex
	issueOp sync.Mutex // order receipts, plan changes and organisation wipes in the inbox
	// early holds turn ends of sessions not known yet: a task may finish
	// before ask has recorded its session (tasks.go).
	early map[string]idleEvent
	// earlyHand holds takeovers of sessions not known yet, in order: the
	// user may open one in a terminal before ask has recorded it.
	earlyHand map[string][]handoverEvent
	// latest is the view not yet handed to Config.Changed, and changing
	// says a delivery is running (manage.go).
	latest   *View
	changing bool
	// memQuery is the 记忆 page's search, kept only while running.
	memQuery string
	// exported is where the last export went, kept only while running.
	exported string
	// sending is the queued change flush has sent and waits on, if any.
	sending string
	// exportErr is why the last export failed.
	exportErr string
	// The Feishu channel's consumer (lark.go).
	larkStop   context.CancelFunc
	larkStatus string
	larkErr    bool
	imWorkers  map[string]*imWorker
	imStopped  map[string]<-chan struct{}
	// fixedPersona is Config.Persona as SetBotPersona last set it.
	fixedPersona  string
	pushingCards  bool      // card states are being sent (cards.go)
	pushingAdopts bool      // pending cards.adopt calls are being retried (adopt.go)
	adoptRetry    time.Time // when the next adopt retry may run
	// roomsSent is the room list the engine last took (hello or
	// rooms.changed); SetRooms compares the current one with it.
	roomsSent []Room
	// delivering is the Trigger flush is handing the engine right now.
	delivering string
	// The SOUL the bot speaks as, as last read (soul.go); identityReady is
	// closed after the first read.
	identity      Identity
	identityErr   string
	identityReady chan struct{}
	identityOnce  sync.Once
	// migrateErr is the last migration problem logged (logged once);
	// soulAnswering is set while a pick on the SOUL card is being applied.
	migrateErr    string
	soulAnswering bool
	// backfillNext is the first run's line still to show and
	// backfillPosting whether a post of it is under way (memory.go).
	backfillNext    *Item
	backfillPosting bool
	// habitTaking holds the speaking-habit cards whose 收下 is being written
	// to the SOUL (learn.go); not saved, so a stop mid-write leaves the card
	// open.
	habitTaking map[string]bool
	// Learning (learn.go): the personal workspaces' conversations read for
	// the day's tidy, whether that read is running, and whether 关于我 is
	// being written.
	digest         *learnDigest
	fetching       bool
	writingProfile bool
	kick           chan struct{}
	ctx            context.Context
	cancel         context.CancelFunc
	wg             sync.WaitGroup
}

// launchWait is how long a launch may take to attach before it counts as
// failed.
const launchWait = 90 * time.Second

// New loads the host state from BotDir. Start begins serving.
func New(cfg Config) (*Host, error) {
	if cfg.IdleAfter == 0 {
		cfg.IdleAfter = 3 * time.Minute
	}
	if cfg.TidyIdle == 0 {
		cfg.TidyIdle = 30 * time.Minute
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Log == nil {
		cfg.Log = func(string, string) {}
	}
	st, err := loadState(cfg.BotDir)
	if err != nil {
		return nil, fmt.Errorf("daily host state: %w", err)
	}
	// Tickets already running when this sidecar started (tasks saved by an
	// older version before cards.adopt existed) keep the old task panel.
	for _, task := range st.Tasks {
		if task != nil && task.TicketID != "" && st.TicketModes[task.TicketID] == "" {
			st.TicketModes[task.TicketID] = "panel"
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	h := &Host{route: newID(), cfg: cfg, st: st, tokens: map[string]time.Time{}, imWorkers: map[string]*imWorker{}, imStopped: map[string]<-chan struct{}{}, asking: map[string]context.CancelFunc{}, kick: make(chan struct{}, 1), ctx: ctx, cancel: cancel}
	h.fixedPersona = cfg.Persona
	h.identityReady = make(chan struct{})
	// Quiet is counted from the start too: no tidy right after a restart.
	h.activity = cfg.Now()
	return h, nil
}

// Start accepts engine connections and runs the timers.
func (h *Host) Start() {
	if h.cfg.OrgListener != nil {
		h.orgToken = newID() + newID()
		if err := h.writeOrgLink(); err != nil {
			h.logf("error", "publishing the org link: %v", err)
		}
		h.wg.Add(1)
		go func() { defer h.wg.Done(); h.acceptOrg() }()
	}
	h.resumeTasks()
	h.repostCards()
	h.requeueCardChecks()
	h.turnLeft()
	h.mu.Lock()
	h.larkRestartLocked()
	for _, channel := range []string{QQ, WeChat} {
		h.listenIMLocked(channel, "")
	}
	h.writeProfileLocked() // a write that failed before the restart
	h.postBackfillLocked() // a first-run line whose post failed before the restart
	if h.cfg.Personal != nil {
		for _, name := range h.st.Learn.Unshare { // deletions that failed before the restart
			go h.removeSharedSkill(name)
		}
	}
	h.mu.Unlock()
	h.wg.Add(2)
	go func() { defer h.wg.Done(); h.accept() }()
	go func() { defer h.wg.Done(); h.loop() }()
	// A bot with a fixed persona has no Soul: watchSoul only lets hello go.
	h.wg.Add(1)
	go func() { defer h.wg.Done(); h.watchSoul() }()
	h.poke()
}

// Close cancels engine processes, closes connections, and waits for exit.
func (h *Host) Close() {
	h.cancel()
	h.cfg.Listener.Close()
	if h.cfg.OrgListener != nil {
		h.cfg.OrgListener.Close()
	}
	h.mu.Lock()
	if e := h.engine; e != nil {
		e.nc.Close()
	}
	if o := h.org; o != nil {
		o.nc.Close()
	}
	h.mu.Unlock()
	h.wg.Wait()
}

func (h *Host) poke() {
	select {
	case h.kick <- struct{}{}:
	default:
	}
}

func (h *Host) logf(level, format string, a ...any) { h.cfg.Log(level, fmt.Sprintf(format, a...)) }

// saveLocked persists the state. Failures are logged and returned; callers
// that acknowledge something to Alcove on the strength of it must check.
// Others keep working from memory and the next change tries again.
func (h *Host) saveLocked() error {
	err := h.st.save(h.cfg.BotDir, h.cfg.Now())
	if err != nil {
		h.logf("error", "saving host state: %v", err)
	}
	return err
}

func newID() string {
	b := make([]byte, 12)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// mainChannel is where conversation-view replies go.
func mainChannel() *ChannelRef {
	return &ChannelRef{Source: "chat", Thread: "main", Address: map[string]string{"view": "daily"}}
}

// routeKey in a channel's address names, as "source:id", the thread its
// ticket listens on when that is not the channel's own: timed tasks, the
// briefing and tidying run on schedule threads but answer in the
// conversation or in Feishu. A card's answer goes back on it (Action).
const routeKey = "route"

// routed is ch with its ticket's thread recorded.
func routed(ch *ChannelRef, t ThreadRef) *ChannelRef {
	out := *ch
	out.Address = map[string]string{routeKey: t.Source + ":" + t.ID}
	for k, v := range ch.Address {
		out.Address[k] = v
	}
	return &out
}

// answerRoute is the thread and channel a card's answer goes on: where the
// card's ticket lives.
func answerRoute(raw json.RawMessage) (ThreadRef, *ChannelRef) {
	thread, ch := ThreadRef{Source: "chat", ID: "main"}, mainChannel()
	if lc, ok := larkChannel(raw); ok {
		thread, ch = ThreadRef{Source: larkSource, ID: lc.Thread}, &lc
	}
	if ic, ok := imChannel(raw); ok {
		thread, ch = ThreadRef{Source: ic.Source, ID: ic.Thread}, &ic
	}
	var c ChannelRef
	if json.Unmarshal(raw, &c) == nil {
		if src, id, ok := strings.Cut(c.Address[routeKey], ":"); ok {
			thread = ThreadRef{Source: src, ID: id}
		}
	}
	return thread, ch
}

// owner is the actor of the person's own conversation input.
var owner = json.RawMessage(`{"source":"chat","id":"owner","name":"我"}`)

// Input takes one thing the user typed in the conversation view. It returns
// once the Trigger is stored, so the caller may acknowledge the input;
// repeated ids are accepted once.
func (h *Host) Input(id, text string, ts time.Time) error {
	return h.InputFiles(id, text, ts, nil)
}

// Attachment is a file the user attached to an input, by its path on this
// machine.
type Attachment struct{ Path, Name string }

// At most this many files of at most this many bytes each are kept per input.
const (
	maxAttachments    = 5
	maxAttachmentSize = 20 << 20
)

// InputFiles is Input with attached files: each is copied into the bot
// workspace (attachments/<input>/) and listed under the text by its copy's
// path, where the main Session reads it. A file that cannot be copied fails
// the input, so Alcove's resend tries again.
func (h *Host) InputFiles(id, text string, ts time.Time, files []Attachment) error {
	if id == "" {
		return errors.New("input needs an id")
	}
	if len(files) > maxAttachments {
		return fmt.Errorf("at most %d files can be attached", maxAttachments)
	}
	h.mu.Lock()
	_, seen := h.st.Inputs[id]
	h.mu.Unlock()
	if seen {
		return nil
	}
	if len(files) > 0 {
		list, err := h.keepAttachments(id, files)
		if err != nil {
			return err
		}
		text = strings.TrimSpace(text + "\n\n附件（已存到本机）：\n" + list)
	}
	if ts.IsZero() {
		ts = h.cfg.Now()
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, seen := h.st.Inputs[id]; seen {
		return nil
	}
	h.st.Inputs[id] = h.cfg.Now()
	n := len(h.st.Backlog)
	h.st.Backlog = append(h.st.Backlog, Trigger{
		ID: "chat-" + id, Source: "chat", Threads: []ThreadRef{{Source: "chat", ID: "main"}},
		Actor: owner, Human: true, Addressed: "direct", At: ts.UTC().Format(time.RFC3339Nano),
		Text: text, Channel: mainChannel(), Meta: map[string]any{"inputId": id},
	})
	pending := h.st.Tidy.Pending
	h.st.Tidy.Pending = true
	if err := h.saveLocked(); err != nil {
		// Not stored: forget it so Alcove's resend is taken again.
		delete(h.st.Inputs, id)
		h.st.Backlog = h.st.Backlog[:n]
		h.st.Tidy.Pending = pending
		return fmt.Errorf("storing the input: %w", err)
	}
	h.activity = h.cfg.Now()
	h.poke()
	return nil
}

// Action handles a click on a card the host posted for an Outbox message
// with actions. confirm/reject/later are recorded by the host (the engine is
// not woken for them); when the message belongs to a Ticket the engine is
// told the outcome with a follow-up Trigger, and when the message asked for
// it (settlement "report") with action.settled, for which the engine is
// started if need be. Unknown ids are an error.
func (h *Host) Action(itemID, actionID string) error {
	h.mu.Lock()
	if _, ok := h.st.Proposals[itemID]; ok {
		h.mu.Unlock()
		it, err := h.AnswerProposal(itemID, actionID)
		if err != nil {
			return err
		}
		go func() {
			if err := h.cfg.Post(h.ctx, it); err != nil {
				h.logf("warn", "updating skill proposal %s: %v", itemID, err)
			}
		}()
		return nil
	}
	if itemID == soulChoiceID && h.st.SoulChoice != nil {
		h.mu.Unlock()
		it, err := h.answerSoulChoice(actionID)
		if err != nil {
			return err
		}
		h.Repost(it)
		return nil
	}
	if _, ok := h.st.Learn.Proposals[itemID]; ok {
		h.mu.Unlock()
		it, err := h.AnswerLearn(itemID, actionID)
		if err != nil {
			return err
		}
		h.Repost(it)
		return nil
	}
	if id, ok := strings.CutPrefix(itemID, orgItemPrefix); ok && h.st.OrgItems[id] != nil {
		h.mu.Unlock()
		return h.orgAction(id, actionID)
	}
	defer h.mu.Unlock()
	if _, ok := h.st.Reminders[itemID]; ok {
		it, err := h.answerReminderLocked(itemID, actionID)
		if err != nil {
			return err
		}
		go func() {
			if err := h.cfg.Post(h.ctx, it); err != nil {
				h.logf("warn", "updating reminder %s: %v", itemID, err)
			}
		}()
		return nil
	}
	c := h.st.Cards[itemID]
	if c == nil {
		return fmt.Errorf("no card %q", itemID)
	}
	if c.Answered != "" {
		return nil
	}
	if ch, ok := imChannel(c.Channel); ok && h.st.IM[ch.Source].Generation != ch.Address["binding"] {
		return errors.New("这张卡片所属的消息通道已改绑")
	}
	var act *MessageAction
	for i := range c.Actions {
		if c.Actions[i].ID == actionID {
			act = &c.Actions[i]
		}
	}
	if act == nil {
		return fmt.Errorf("card %q has no action %q", itemID, actionID)
	}
	prevAnswered, prevBacklog, prevSettled, prevActivity := c.Answered, len(h.st.Backlog), len(h.st.Settled), h.activity
	c.Answered = act.ID
	if c.Settlement == "report" {
		// Not a Trigger: this is the one way the engine learns that the
		// person themselves chose, and nothing typed into the conversation
		// can stand in for it.
		h.st.Settled = append(h.st.Settled, Settled{MessageID: itemID, ActionID: act.ID, Kind: act.Kind, At: h.cfg.Now().UTC().Format(time.RFC3339Nano)})
		h.activity = h.cfg.Now()
	}
	if c.TicketID != "" {
		// The answer goes where the card's ticket lives: a card from a
		// Feishu conversation (shown here too) answers on its thread, one
		// from a timed task on its schedule thread.
		thread, ch := answerRoute(c.Channel)
		h.st.Backlog = append(h.st.Backlog, Trigger{
			ID: "action-" + itemID + "-" + act.ID, Source: "chat", Threads: []ThreadRef{thread},
			Actor: owner, Human: true, Addressed: "direct", At: h.cfg.Now().UTC().Format(time.RFC3339Nano),
			Text: act.Label, Channel: ch,
			Meta: map[string]any{"action": map[string]string{"messageId": itemID, "actionId": act.ID, "kind": act.Kind}},
		})
		h.activity = h.cfg.Now()
	}
	// The click is acknowledged and its buttons removed only once stored, so
	// a failed save leaves the card answerable.
	if err := h.saveLocked(); err != nil {
		c.Answered, h.st.Backlog, h.st.Settled, h.activity = prevAnswered, h.st.Backlog[:prevBacklog], h.st.Settled[:prevSettled], prevActivity
		return fmt.Errorf("could not store the action: %w", err)
	}
	it := cardItem(itemID, c)
	go func() {
		if err := h.cfg.Post(h.ctx, it); err != nil {
			h.logf("warn", "updating card %s: %v", itemID, err)
		}
	}()
	h.poke()
	return nil
}

// Owns reports whether an item in the conversation view is this host's: the
// sidecar runs two (the person's bot and the organisation's) over one view.
func (h *Host) Owns(itemID string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if id, ok := strings.CutPrefix(itemID, orgItemPrefix); ok && h.st.OrgItems[id] != nil {
		return true
	}
	_, card := h.st.Cards[itemID]
	_, rem := h.st.Reminders[itemID]
	_, prop := h.st.Proposals[itemID]
	return card || rem || prop
}

// repostCards shows the unanswered cards and reminders again: Alcove keeps the
// conversation view across restarts but not the cards' buttons.
func (h *Host) repostCards() {
	h.mu.Lock()
	var items []Item
	for id, c := range h.st.Cards {
		if c.Answered == "" {
			items = append(items, cardItem(id, c))
		}
	}
	for id, r := range h.st.Reminders {
		if r.Answered == "" {
			items = append(items, reminderItem(id, r))
		}
	}
	for id, p := range h.st.Proposals {
		if p.Answered == "" {
			items = append(items, proposalItem(id, p))
		}
	}
	type botItem struct {
		bot string
		it  Item
	}
	var orgItems []botItem
	for id, o := range h.st.OrgItems {
		if o.Answered == "" && len(o.Actions) > 0 {
			orgItems = append(orgItems, botItem{o.Bot, orgItemView(id, o)})
		}
	}
	if c := h.st.SoulChoice; c != nil && c.Answered == "" {
		items = append(items, soulChoiceItem(c, h.cfg.PersonalDir))
	}
	for id, p := range h.st.Learn.Proposals {
		if p.Answered == "" {
			items = append(items, learnItemOf(id, p))
		}
	}
	h.mu.Unlock()
	if len(items)+len(orgItems) == 0 {
		return
	}
	h.wg.Add(1)
	go func() {
		defer h.wg.Done()
		for _, it := range items {
			if err := h.cfg.Post(h.ctx, it); err != nil {
				h.logf("warn", "showing card %s again: %v", it.ID, err)
			}
		}
		for _, o := range orgItems {
			if err := h.postOrg(h.ctx, o.bot, o.it); err != nil {
				h.logf("warn", "showing card %s again: %v", o.it.ID, err)
			}
		}
	}()
}

func cardItem(id string, c *card) Item {
	it := Item{ID: id, Title: "日常", Text: c.Text, TS: c.At}
	var links []string
	for _, a := range c.Actions {
		if a.Kind == "deeplink" {
			links = append(links, fmt.Sprintf("[%s](%s)", a.Label, a.URL))
			continue
		}
		if c.Answered != "" {
			continue
		}
		style := ""
		switch a.Kind {
		case "confirm":
			style = "primary"
		case "reject":
			style = "danger"
		}
		it.Actions = append(it.Actions, Button{ID: a.ID, Label: a.Label, Style: style})
	}
	if len(links) > 0 {
		it.Text += "\n\n" + strings.Join(links, " · ")
	}
	if c.Answered != "" {
		for _, a := range c.Actions {
			if a.ID == c.Answered {
				it.Text += "\n\n已选：**" + a.Label + "**"
			}
		}
	}
	return it
}

// Schedules returns the host's copy of the engine's schedules, by time.
func (h *Host) Schedules() []Schedule {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]Schedule, 0, len(h.st.Schedules))
	for _, s := range h.st.Schedules {
		if s.Action.Kind != "wake" {
			out = append(out, s)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].At < out[j].At })
	return out
}

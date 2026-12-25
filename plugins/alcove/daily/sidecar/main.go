// Command daily-sidecar is the Alcove side of the personal daily bot
// (Dovetail SPEC section 5): a sidecar speaking Alcove host extension
// protocol v1 on stdio and the host end of the daily-tools host interface v1
// on a local pipe or socket. Alcove keeps it running for as long as Alcove
// runs.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	alcove "github.com/yiyiSmallti/precinct-dovetail/sdk/alcove-plugin-go"

	"github.com/yiyiSmallti/precinct-dovetail/plugins/alcove/daily/internal/host"
	"github.com/yiyiSmallti/precinct-dovetail/plugins/alcove/daily/internal/ipc"
)

// Name is the package name Alcove checks against ready.
const Name = "@precinct/daily"

// version is set at build time (-ldflags "-X main.version=...").
var version = "0.1.0-dev"

// A tagged E2E sidecar can substitute a scripted transport for this host.
var newIMTransport = host.NativeIMTransport

// The sidecar runs two bots over one conversation view: the person's own
// (h, workspace bot/) and, for an organisation member, the organisation's
// (org, workspace bot-org/), which alone serves the org link to the cloister
// plugin and replicates its workspace with the cloud. The person's bot never
// sees org turns, and its data never leaves the device.
type plugin struct {
	alcove.Base
	ah          *alcove.Host
	h           *host.Host
	org         *host.Host
	cleanup     func()
	stopOnce    sync.Once
	engineEntry string
	// The bots living on this device (bots.go), when Alcove grants bots.
	bots bots
	// orgCode runs the organisation's code Issues as org:code's cards
	// (orgcode.go); nil without bots or local tasks.
	orgCode *orgCode
}

// dataDir is Alcove's data dir: ALCOVE_DATA_DIR, else %LOCALAPPDATA%\Alcove
// on Windows, ~/Library/Application Support/Alcove on macOS,
// $XDG_DATA_HOME/alcove (default ~/.local/share/alcove) elsewhere.
func dataDir() (string, error) {
	if d := os.Getenv("ALCOVE_DATA_DIR"); d != "" {
		return d, nil
	}
	home, _ := os.UserHomeDir()
	switch runtime.GOOS {
	case "windows":
		d := os.Getenv("LOCALAPPDATA")
		if d == "" {
			return "", errors.New("LOCALAPPDATA is not set")
		}
		return filepath.Join(d, "Alcove"), nil
	case "darwin":
		return filepath.Join(home, "Library", "Application Support", "Alcove"), nil
	}
	if d := os.Getenv("XDG_DATA_HOME"); d != "" {
		return filepath.Join(d, "alcove"), nil
	}
	return filepath.Join(home, ".local", "share", "alcove"), nil
}

// BotDir and OrgBotDir are the two bot workspaces under the data dir.
const (
	BotDir    = "bot"
	OrgBotDir = "bot-org"
)

// BotSkillsDir holds the copies of the bots' skills their workers read.
const BotSkillsDir = "bot-skills"

func (p *plugin) Ready(ctx context.Context, hello alcove.Hello, ah *alcove.Host) (alcove.Ready, error) {
	for _, c := range []string{"inbox", "background"} {
		if !hello.Has(c) {
			return alcove.Ready{}, fmt.Errorf("the daily bot needs the %s capability", c)
		}
	}
	p.ah = ah
	p.bots.ah = ah
	data, err := dataDir()
	if err != nil {
		return alcove.Ready{}, err
	}
	dir, orgDir := filepath.Join(data, BotDir), filepath.Join(data, OrgBotDir)
	for _, d := range []string{dir, orgDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return alcove.Ready{}, err
		}
	}
	// Before the org bot had a workspace of its own the link was published
	// in bot/: a cloister plugin of that time must not find a stale one.
	os.Remove(filepath.Join(dir, host.OrgLinkFile))
	var cleanups []func()
	all := func() {
		for _, c := range cleanups {
			c()
		}
	}
	listen := func(what string) (net.Listener, string, error) {
		ln, endpoint, cleanup, err := ipc.Listen()
		if err != nil {
			all()
			return nil, "", fmt.Errorf("%s endpoint: %w", what, err)
		}
		cleanups = append(cleanups, cleanup)
		return ln, endpoint, nil
	}
	ln, endpoint, err := listen("daily-tools")
	if err != nil {
		return alcove.Ready{}, err
	}
	orgEngLn, orgEngEndpoint, err := listen("org bot daily-tools")
	if err != nil {
		return alcove.Ready{}, err
	}
	// The org link for the cloister plugin (host/org.go).
	orgLn, orgEndpoint, err := listen("org link")
	if err != nil {
		return alcove.Ready{}, err
	}
	// PRECINCT_DAILY_IDLE_AFTER (a Go duration) shortens the idle wait for
	// end-to-end runs.
	idle, _ := time.ParseDuration(os.Getenv("PRECINCT_DAILY_IDLE_AFTER"))
	tidyIdle, _ := time.ParseDuration(os.Getenv("PRECINCT_DAILY_TIDY_IDLE"))
	entry := p.engineEntry
	if entry == "" {
		exe, err := os.Executable()
		if err != nil {
			all()
			return alcove.Ready{}, err
		}
		entry = filepath.Join(filepath.Dir(filepath.Dir(exe)), "engine", "engine.mjs")
	}
	node := os.Getenv("ALCOVE_NODE")
	launchIn := func(dir string) func(context.Context, map[string]string) error {
		return func(ctx context.Context, env map[string]string) error {
			if node == "" {
				return errors.New("ALCOVE_NODE is unset")
			}
			cmd := exec.CommandContext(ctx, node, entry)
			cmd.Dir = dir
			cmd.Env = []string{"DAILY_TOOLS_HOST=" + env["DAILY_TOOLS_HOST"], "DAILY_TOOLS_HOST_TOKEN=" + env["DAILY_TOOLS_HOST_TOKEN"]}
			// DAILY_CODE_LIMITS (JSON) shortens the coding tasks' waits and limits for end-to-end runs.
			if limits := os.Getenv("DAILY_CODE_LIMITS"); limits != "" {
				cmd.Env = append(cmd.Env, "DAILY_CODE_LIMITS="+limits)
			}
			cmd.Stderr = os.Stderr
			return cmd.Run()
		}
	}
	cfg := host.Config{
		BotDir: dir, DataDir: data, IM: newIMTransport(data), Listener: ln, Endpoint: endpoint, Version: version, IdleAfter: idle, TidyIdle: tidyIdle,
		Launch: launchIn(dir), Agents: ah,
		Post: func(ctx context.Context, it host.Item) error {
			return ah.InboxPost(ctx, inboxItem(it))
		},
		Log: ah.Log,
		Changed: func(v host.View) {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			for _, page := range append(pages(v), introFor(v)) {
				if err := ah.UIUpdate(ctx, page["id"].(string), page); err != nil {
					ah.Log("warn", fmt.Sprintf("updating page %s: %v", page["id"], err))
				}
			}
		},
	}
	// Work that needs files or commands runs in a workspace the person
	// picks when this host can ask for one.
	if hello.Has("workspace_task") {
		cfg.StartTask = func(ctx context.Context, req host.TaskRequest) (host.TaskStart, error) {
			res, err := ah.TaskStart(ctx, alcove.TaskRequest{ID: req.ID, Title: req.Title, Prompt: req.Prompt, Detail: req.Detail, Origin: req.Origin,
				Executor: req.Executor, Worktree: req.Worktree, ReuseOf: req.ReuseOf, Base: req.Base, CardID: req.CardID, Bot: req.Bot, ReviewCard: req.ReviewCard})
			if err != nil || !res.Accepted {
				return host.TaskStart{Reason: res.Reason}, err
			}
			out := host.TaskStart{Accepted: true, Workspace: res.WorkspaceID, Session: res.SessionID,
				BaseSHA: res.BaseSHA, WorktreePath: res.WorktreePath, Branch: res.Branch}
			if ws, err := ah.WorkspaceList(ctx); err == nil {
				for _, w := range ws {
					if w.ID == res.WorkspaceID {
						out.Name = w.Name
					}
				}
			}
			return out, nil
		}
		cfg.PromptTask = func(ctx context.Context, ws, sid, text string) error {
			_, err := ah.SessionPrompt(ctx, ws, sid, text)
			return err
		}
		cfg.CancelTask = func(ctx context.Context, ws, sid string) error {
			_, err := ah.SessionCancel(ctx, ws, sid)
			return err
		}
		cfg.Worktree = ah.WorktreeCall
		cfg.Executors = func(ctx context.Context) ([]host.ExecutorInfo, error) {
			res, err := ah.RuntimeProviders(ctx)
			if err != nil {
				return nil, err
			}
			// Only ready providers, and none while local execution is off
			// (ADR 0008 F-1); the cloud-sandbox entry is Cloister bothost's,
			// never this device host's.
			if !res.LocalEnabled {
				return []host.ExecutorInfo{}, nil
			}
			out := []host.ExecutorInfo{}
			for _, p := range res.Providers {
				if !p.Ready {
					continue
				}
				out = append(out, host.ExecutorInfo{ID: p.Kind, Label: p.Title, Kind: p.Kind, Mode: p.Mode})
			}
			return out, nil
		}
	}
	// The task panel (ADR 0008): engine tickets become rows, edits go back.
	if hello.Has("task_source") {
		cfg.UpsertPanelTask = func(ctx context.Context, t host.PanelTask) error {
			row := alcove.PanelTask{
				ID: t.ID, ParentID: t.ParentID, Title: t.Title, State: t.State, Origin: t.Origin,
				WorkspaceID: t.WorkspaceID, Worktree: t.Worktree, Executor: t.Executor,
				Order: t.Order, Editable: t.Editable, Detail: t.Detail, Issue: issueRef(t.Issue),
			}
			for _, a := range t.Attempts {
				p := alcove.PanelAttempt{ID: a.ID, Attempt: a.Attempt, RetryOf: a.RetryOf, State: a.State, Executor: a.Executor,
					StartedAt: a.StartedAt, EndedAt: a.EndedAt, EndedReason: a.EndedReason}
				if a.Report != nil {
					p.Summary = a.Report.Summary
				}
				row.Attempts = append(row.Attempts, p)
			}
			for _, g := range t.Gates {
				row.Gates = append(row.Gates, alcove.PanelGate{ID: g.ID, Question: g.Question, Options: g.Options, Attempt: g.Attempt,
					State: g.State, Answer: g.Answer, AnsweredBy: g.AnsweredBy, AnsweredAt: g.AnsweredAt})
			}
			for _, a := range t.Actions {
				row.Actions = append(row.Actions, alcove.PanelAction{ID: a.ID, Label: a.Label, Style: a.Style})
			}
			if t.Deliverable != nil {
				row.Deliverable = &alcove.PanelDeliverable{Kind: t.Deliverable.Kind, Summary: t.Deliverable.Summary, URL: t.Deliverable.URL}
			}
			return ah.UpsertTask(ctx, row)
		}
		cfg.RemovePanelTask = func(ctx context.Context, id string) error {
			return ah.RemoveTask(ctx, id)
		}
	}
	// The board's card updates and adoption (ADR 0012): a host with the
	// task panel or bots may also support cards.adopt/cards.update; an old
	// host answers method-not-found and adoptTicket keeps the task panel.
	if hello.Has("task_source") || hello.Has("bots") {
		cfg.UpdateCard = p.bots.updateCard
		cfg.AdoptCard = p.bots.adoptCard("index")
		cfg.CardCheck = p.bots.checkCard("index")
	}
	// Learning about the person, for the personal bot only: the org bot's
	// workspace follows it to the org's cloud (host/learn.go).
	if hello.Has("personal_context") && hello.Has("personal_history") {
		cfg.Personal = personalContext{ah}
	}
	// Both bots speak as Alcove's SOUL (Charter ADR 0010): the person's
	// own, or for the org bot the default with their name; only the
	// personal bot moves its old persona there and adds learned habits.
	if hello.Has("personal_context") {
		cfg.Soul, cfg.SoulWriter, cfg.PersonalDir = soulSource{ah, false}, personalContext{ah}, filepath.Join(data, "personal")
	}
	// The org bot: no pages of its own (its settings are the organisation's),
	// no personal message channels or local tasks; what it shows goes into the same view.
	orgCfg := host.Config{
		BotDir: orgDir, Listener: orgEngLn, Endpoint: orgEngEndpoint, Version: version, IdleAfter: idle, TidyIdle: tidyIdle,
		OrgListener: orgLn, OrgEndpoint: orgEndpoint,
		Launch: launchIn(orgDir), Agents: ah, Post: cfg.Post, Log: func(level, msg string) { ah.Log(level, "org bot: "+msg) },
		UpsertPanelTask: cfg.UpsertPanelTask, RemovePanelTask: cfg.RemovePanelTask,
	}
	if hello.Has("personal_context") {
		orgCfg.Soul = soulSource{ah, true}
	}
	// The org bot picks among this device's executors, which cloister runs
	// in the mapped repository workspace, and the cloud sandbox (ADR 0008).
	if cfg.Executors != nil {
		local := cfg.Executors
		orgCfg.Executors = func(ctx context.Context) ([]host.ExecutorInfo, error) {
			list, err := local(ctx)
			return p.orgCode.executors(withCloudSandbox(list)), err
		}
	}
	// The board and the bots (ADR 0012); an Alcove without them leaves
	// everything as it was.
	if hello.Has("bots") {
		p.bots.init(ah, func(info alcove.BotInfo) (host.Config, func(), error) {
			id, dir := info.ID, info.Dir
			ln, endpoint, cleanup, err := ipc.Listen()
			if err != nil {
				return host.Config{}, nil, fmt.Errorf("bot %s daily-tools endpoint: %w", id, err)
			}
			// No pages, personal channels or learning: what Alcove keeps of
			// a bot is its folder; its persona comes with it.
			bc := host.Config{
				BotDir: dir, Listener: ln, Endpoint: endpoint, Version: version, IdleAfter: idle, TidyIdle: tidyIdle,
				Launch: launchIn(dir), Agents: ah, Log: func(level, msg string) { ah.Log(level, "bot "+id+": "+msg) },
				UpsertPanelTask: cfg.UpsertPanelTask, RemovePanelTask: cfg.RemovePanelTask,
			}
			// The organisation's bots live under bot-org/bots/ and think
			// through the organisation's route (cloister's launch hook);
			// they get none of the person's workspaces (ADR 0012 design 8).
			// The coding bot's organisation instance is the exception: its
			// cards are the organisation's code Issues, each placed by
			// Alcove in the organisation workspace of the Issue's repository
			// (ADR 0011 C5), never in one of the person's.
			if !info.Org || info.Coding {
				bc.SkillsOut = filepath.Join(data, BotSkillsDir, id)
				bc.StartTask, bc.PromptTask, bc.CancelTask, bc.Executors = cfg.StartTask, cfg.PromptTask, cfg.CancelTask, cfg.Executors
				// Its tasks run only on its own executors (hands.executors).
				if cfg.StartTask != nil && cfg.Executors != nil {
					bc.Executors = p.bots.executorsOf(id, cfg.Executors)
					bc.StartTask = p.bots.startTaskOf(id, cfg.StartTask, cfg.Executors)
				}
				// The coding bot's cards are coding tasks (ADR 0011): the
				// host's worktree delivery is its.
				if info.Coding {
					bc.Worktree = cfg.Worktree
				}
				// A member's bot the organisation lets take its code Issues
				// runs them as the coding bot does (pstack's stages, its own
				// executors), with its skills in their briefs; its chat
				// starts coding tasks of its own only if its bot.json has
				// code_task, and answers for the Issues' either way. One the
				// policy stopped keeps that until its Issues under way end.
				if p.bots.codesIssues(info) {
					bc.Worktree, bc.BriefRules = cfg.Worktree, true
					bc.IssuesOnly = !info.Coding && !slices.Contains(info.Tools, "code_task")
				}
			}
			return bc, cleanup, nil
		})
		if cfg.StartTask != nil {
			p.orgCode = newOrgCode(p, data)
			orgCfg.ProjectCode = p.orgCode.projectCode
			// An Issue a bot takes is that bot's to report: its receipt,
			// plan and outcome go to the bot's conversation.
			orgCfg.IssueOwner = p.orgCode.issueOwner
			orgCfg.PostBot = func(ctx context.Context, bot string, it host.Item) error { return ah.BotsPost(ctx, bot, inboxItem(it)) }
			p.bots.synced, p.bots.holding, p.bots.started = p.orgCode.cardSynced, p.orgCode.holds, p.orgCode.heal
		}
		cfg.Contacts = p.bots.contactsFor("")
		cfg.CreateCard = p.bots.createCard("index")
		cfg.AdoptCard = p.bots.adoptCard("index")
		cfg.CardCheck = p.bots.checkCard("index")
		cfg.ListWorkspaces = p.bots.listWorkspaces
		cfg.CreateWorkspace = p.bots.createWorkspace
		cfg.UpdateCard = p.bots.updateCard
	}
	h, err := host.New(cfg)
	if err != nil {
		all()
		return alcove.Ready{}, err
	}
	orgCfg.SoulAfter = h.IdentityReady()
	org, err := host.New(orgCfg)
	if err != nil {
		all()
		return alcove.Ready{}, err
	}
	p.h, p.org, p.cleanup = h, org, all
	h.Start()
	org.Start()
	if hello.Has("bots") {
		p.bots.index = h
		// The org Index may have said hello before the list came: it learns
		// org:code and the members' bots that take Issues now.
		go func() {
			p.bots.load()
			p.refreshExecutors()
		}()
	}
	v := h.View()
	var ui []json.RawMessage
	for _, c := range append(pages(v), introFor(v)) {
		b, _ := json.Marshal(c)
		ui = append(ui, b)
	}
	return alcove.Ready{Name: Name, Version: version, UIContributions: ui}, nil
}

func (p *plugin) OnInboxInput(ctx context.Context, in alcove.InboxInput) error {
	if title, body, ok := issueCommand(in.Text); ok {
		p.chatIssue(in.ID, title, body, func(ctx context.Context, it alcove.InboxItem) error { return p.ah.InboxPost(ctx, it) })
		return nil
	}
	ts, _ := time.Parse(time.RFC3339Nano, in.TS)
	files := make([]host.Attachment, 0, len(in.Attachments))
	for _, a := range in.Attachments {
		files = append(files, host.Attachment{Path: a.Path, Name: a.Name})
	}
	return p.h.InputFiles(in.ID, in.Text, ts, files)
}

func (p *plugin) OnUIAction(ctx context.Context, a alcove.UIAction) error {
	switch a.ContributionID {
	case "reminders":
		if id, ok := strings.CutPrefix(a.Action, "cancel:"); ok {
			return p.h.RemoveSchedule(id)
		}
		if id, ok := strings.CutPrefix(a.Action, "unsnooze:"); ok {
			return p.h.CancelSnooze(id)
		}
		if a.Action == "briefing" {
			var q struct {
				Values struct {
					On   bool   `json:"on"`
					Time string `json:"time"`
				} `json:"values"`
			}
			if err := json.Unmarshal(a.Payload, &q); err != nil {
				return err
			}
			return p.h.SetBriefing(q.Values.On, q.Values.Time)
		}
		return fmt.Errorf("unknown action %q", a.Action)
	case "memory":
		if id, ok := strings.CutPrefix(a.Action, "forget:"); ok {
			return p.h.Forget(id)
		}
		if id, ok := strings.CutPrefix(a.Action, "undo:"); ok {
			return p.h.UndoTidy(id)
		}
		if day, ok := strings.CutPrefix(a.Action, "forget-day:"); ok {
			return p.h.ForgetDay(day)
		}
		var form struct {
			Values map[string]any `json:"values"`
		}
		value := func(id string) string { s, _ := form.Values[id].(string); return s }
		on := func(id string) bool { b, _ := form.Values[id].(bool); return b }
		if id, ok := strings.CutPrefix(a.Action, "save:"); ok {
			if err := json.Unmarshal(a.Payload, &form); err != nil {
				return err
			}
			return p.h.EditMemory(id, value("label:"+id), value("text:"+id), on("pin:"+id))
		}
		switch a.Action {
		case "add":
			if err := json.Unmarshal(a.Payload, &form); err != nil {
				return err
			}
			return p.h.EditMemory("", value("new-label"), value("new-text"), on("new-pin"))
		case "export":
			// PRECINCT_DAILY_EXPORT_DIR is for tests; the Downloads folder otherwise.
			return p.h.ExportMemory(os.Getenv("PRECINCT_DAILY_EXPORT_DIR"))
		case "search", "search-clear":
			if err := json.Unmarshal(a.Payload, &form); err != nil {
				return err
			}
			q := value("q")
			if a.Action == "search-clear" {
				q = ""
			}
			p.h.SetMemoryQuery(q)
			return nil
		}
		if id, ok := strings.CutPrefix(a.Action, "profile-off:"); ok {
			return p.h.SetProfileItem(id, false)
		}
		if id, ok := strings.CutPrefix(a.Action, "profile-on:"); ok {
			return p.h.SetProfileItem(id, true)
		}
		if verb, id, ok := strings.Cut(a.Action, ":"); ok && (verb == "learn-take" || verb == "learn-decline") {
			it, err := p.h.AnswerLearn(id, strings.TrimPrefix(verb, "learn-"))
			if err != nil {
				return err
			}
			p.h.Repost(it)
			return nil
		}
		if a.Action == "learn" {
			var q struct {
				Values struct {
					Learn      bool `json:"learn"`
					Workspaces bool `json:"workspaces"`
				} `json:"values"`
			}
			if err := json.Unmarshal(a.Payload, &q); err != nil {
				return err
			}
			return p.h.SetLearn(q.Values.Learn, q.Values.Workspaces)
		}
		if a.Action == "tidy" {
			var q struct {
				Values struct {
					Memory bool `json:"memory"`
					Skills bool `json:"skills"`
				} `json:"values"`
			}
			if err := json.Unmarshal(a.Payload, &q); err != nil {
				return err
			}
			return p.h.SetTidy(q.Values.Memory, q.Values.Skills)
		}
		return fmt.Errorf("unknown action %q", a.Action)
	case "todos":
		if a.Action == "add" {
			var q struct {
				Values struct {
					Text string `json:"text"`
				} `json:"values"`
			}
			if err := json.Unmarshal(a.Payload, &q); err != nil {
				return err
			}
			return p.h.AddTodo(q.Values.Text)
		}
		verb, id, _ := strings.Cut(a.Action, ":")
		switch verb {
		case "done", "reopen":
			return p.h.TodoDone(id, verb == "done")
		case "remove":
			return p.h.RemoveTodo(id)
		}
		return fmt.Errorf("unknown action %q", a.Action)
	case "skills":
		var q struct {
			Values struct {
				Name string `json:"name"`
				When string `json:"when"`
				How  string `json:"how"`
				Path string `json:"path"`
			} `json:"values"`
		}
		if err := json.Unmarshal(a.Payload, &q); err != nil {
			return err
		}
		switch a.Action {
		case "create":
			return p.h.CreateSkill(q.Values.Name, q.Values.When, q.Values.How)
		case "import":
			return p.h.ImportSkill(q.Values.Path)
		}
		if name, ok := strings.CutPrefix(a.Action, "delete:"); ok {
			return p.h.RemoveSkill(name)
		}
		if verb, id, ok := strings.Cut(a.Action, ":"); ok && (verb == "take" || verb == "decline") {
			it, err := p.h.AnswerProposal(id, verb)
			if err == nil {
				p.h.Repost(it)
			}
			return err
		}
		return fmt.Errorf("unknown action %q", a.Action)
	case "channels":
		switch a.Action {
		case "lark":
			var q struct {
				Values struct {
					On     bool   `json:"on"`
					Mirror bool   `json:"mirror"`
					CLI    string `json:"cli"`
				} `json:"values"`
			}
			if err := json.Unmarshal(a.Payload, &q); err != nil {
				return err
			}
			return p.h.SetLark(q.Values.On, q.Values.CLI, q.Values.Mirror)
		case "unbind":
			return p.h.UnbindLark()
		}
		channel, action, _ := strings.Cut(a.Action, ":")
		if channel == host.QQ || channel == host.WeChat {
			switch action {
			case "pair":
				return p.h.PairIM(channel)
			case "cancel-pair":
				return p.h.CancelIMPair(channel)
			case "pause":
				return p.h.SetIM(channel, false)
			case "resume":
				return p.h.SetIM(channel, true)
			case "unbind":
				return p.h.UnbindIM(channel)
			}
		}
		return fmt.Errorf("unknown action %q", a.Action)
	}
	// A card in the view: whichever bot posted it answers.
	if p.org != nil && p.org.Owns(a.ContributionID) {
		return p.org.Action(a.ContributionID, a.Action)
	}
	for _, b := range p.bots.hosts() {
		if b.Owns(a.ContributionID) {
			return b.Action(a.ContributionID, a.Action)
		}
	}
	return p.h.Action(a.ContributionID, a.Action)
}

func (p *plugin) OnSessionIdle(ev alcove.SessionIdle) {
	bots := p.bots.hosts()
	if ev.RuntimeID != "" {
		for _, h := range append([]*host.Host{p.h, p.org}, bots...) {
			if h != nil && h.AgentIdle(ev) {
				break
			}
		}
		return
	}
	// A task session is the personal bot's unless a bot started it, or
	// is starting one and may not have recorded its session yet.
	took := false
	for _, b := range bots {
		if b.TakesSessionIdle(ev.SessionID) {
			b.SessionIdle(ev.SessionID, ev.Text, ev.Error)
			took = true
		}
	}
	if p.h != nil && (!took || p.h.TakesSessionIdle(ev.SessionID)) {
		p.h.SessionIdle(ev.SessionID, ev.Text, ev.Error)
	}
}

// OnTaskHandover tells the coding task whose lead session the user took
// into a terminal, or gave back (ADR 0011「在终端里接手」).
func (p *plugin) OnTaskHandover(ev alcove.TaskHandover) {
	for _, h := range append([]*host.Host{p.h, p.org}, p.bots.hosts()...) {
		if h != nil && h.TaskHandover(ev.SessionID, ev.State, ev.Terminal) {
			return
		}
	}
}

func (p *plugin) Shutdown(ctx context.Context) error {
	p.stop()
	return nil
}

func (p *plugin) stop() {
	p.stopOnce.Do(func() {
		p.orgCode.close()
		p.bots.closeAll()
		if p.h != nil {
			p.h.Close()
			p.org.Close()
			p.cleanup()
		}
	})
}

func main() {
	p := &plugin{}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	err := alcove.Serve(ctx, p)
	p.stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, "daily-sidecar:", err)
		os.Exit(1)
	}
}

// personalContext is Alcove's personal context as the host package uses
// it.
type personalContext struct{ ah *alcove.Host }

func (c personalContext) History(ctx context.Context, after string, limit int) (host.History, error) {
	page, err := c.ah.PersonalHistory(ctx, after, limit)
	if err != nil {
		return host.History{}, err
	}
	out := host.History{Next: page.Next, More: page.More}
	for _, cv := range page.Conversations {
		hc := host.Conversation{WorkspaceID: cv.WorkspaceID, TaskID: cv.TaskID, Workspace: cv.Workspace, Title: cv.Title, UpdatedAt: cv.UpdatedAt, Cursor: cv.Cursor, Cut: cv.Cut}
		for _, m := range cv.Messages {
			hc.Messages = append(hc.Messages, host.HistoryMessage{Role: m.Role, Text: m.Text})
		}
		out.Conversations = append(out.Conversations, hc)
	}
	return out, nil
}

func (c personalContext) Profile(ctx context.Context) (string, error) {
	pc, err := c.ah.PersonalGet(ctx)
	return pc.Profile, err
}

func (c personalContext) SetProfile(ctx context.Context, text string) error {
	return c.ah.PersonalSetProfile(ctx, text)
}

func (c personalContext) PutSkill(ctx context.Context, name, description, body string) error {
	return c.ah.PersonalPutSkill(ctx, alcove.PersonalSkill{Name: name, Description: description, Body: body})
}

func (c personalContext) RemoveSkill(ctx context.Context, name string) error {
	return c.ah.PersonalRemoveSkill(ctx, name)
}

func (c personalContext) SetSoul(ctx context.Context, text string) error {
	return c.ah.PersonalSetSoul(ctx, text)
}

func (c personalContext) AppendSoulHabit(ctx context.Context, line string) error {
	return c.ah.PersonalAppendSoulHabit(ctx, line)
}

// soulSource reads the SOUL a bot speaks as: the person's, or with org the
// organisation's (the default with the person's name).
type soulSource struct {
	ah  *alcove.Host
	org bool
}

func (s soulSource) Soul(ctx context.Context) (host.Identity, error) {
	pc, err := s.ah.PersonalGet(ctx)
	if err != nil {
		return host.Identity{}, err
	}
	soul := pc.Soul
	if s.org {
		soul = pc.OrgSoul
	}
	if soul == nil {
		return host.Identity{}, errors.New("this Alcove gives no SOUL (personal.get has no soul)")
	}
	return host.Identity{Name: soul.Name, Text: soul.Text, Baseline: soul.Baseline, Raw: soul.Raw, Custom: soul.Custom}, nil
}

// OnProvidersChanged forwards Alcove's provider list change to both engines
// as executors.changed (ADR 0008 F-1); one that is not attached misses it.
func (p *plugin) OnProvidersChanged(res alcove.RuntimeProvidersResult) {
	device := func() []host.ExecutorInfo {
		list := []host.ExecutorInfo{}
		if res.LocalEnabled {
			for _, pr := range res.Providers {
				if pr.Ready {
					list = append(list, host.ExecutorInfo{ID: pr.Kind, Label: pr.Title, Kind: pr.Kind, Mode: pr.Mode})
				}
			}
		}
		return list
	}
	forward := func(h *host.Host, org bool) {
		if h == nil {
			return
		}
		list := device()
		if org {
			list = p.orgCode.executors(withCloudSandbox(list))
		}
		h.ExecutorsChanged(list)
	}
	forward(p.h, false)
	forward(p.org, true)
	for id, b := range p.bots.byID() {
		if b != nil {
			b.ExecutorsChanged(botExecutors(device(), p.bots.hands(id)))
		}
	}
}

// withCloudSandbox adds the org's cloud sandbox to a device's executors:
// only the org bot dispatches there.
func withCloudSandbox(list []host.ExecutorInfo) []host.ExecutorInfo {
	return append(list, host.ExecutorInfo{ID: "cloud-sandbox", Label: "云沙盒", Kind: "cloud-sandbox"})
}

// OnTaskEdit forwards a panel edit to the engine as plan.update; Alcove
// shows the answer on the panel.
func (p *plugin) OnTaskEdit(id string, change map[string]any) alcove.TaskEditResult {
	// Org ticket ids belong to the org bot's engine; the rest to the
	// person's. The panel rows of one never reach the other.
	h := p.h
	if p.org != nil && p.org.HasPanelTicket(id) {
		h = p.org
	}
	for _, b := range p.bots.hosts() {
		if b.HasPanelTicket(id) {
			h = b
		}
	}
	if h == nil {
		return alcove.TaskEditResult{Accepted: false, Reason: "the bot is not running"}
	}
	accepted, reason := h.PanelEdit(id, change)
	return alcove.TaskEditResult{Accepted: accepted, Reason: reason}
}

// inboxItem is a host item as the conversation view takes it (inbox.post,
// bots.post).
func inboxItem(it host.Item) alcove.InboxItem {
	item := alcove.InboxItem{ID: it.ID, Kind: "message", Text: it.Text, Issue: issueRef(it.Issue)}
	if !it.TS.IsZero() {
		item.TS = it.TS.UTC().Format(time.RFC3339)
	}
	if it.Title != "" || len(it.Actions) > 0 {
		card := &alcove.Card{Title: it.Title, Body: it.Text, Actions: []alcove.CardAction{}}
		for _, b := range it.Actions {
			card.Actions = append(card.Actions, alcove.CardAction{ID: b.ID, Label: b.Label, Style: b.Style})
		}
		item.Kind, item.Text, item.Card = "card", "", card
	}
	return item
}

// issueRef is the Issue a host item or panel task is about, as Alcove
// takes it.
func issueRef(i *host.Issue) *alcove.IssueRef {
	if i == nil {
		return nil
	}
	return &alcove.IssueRef{ID: i.ID, Title: i.Title, Step: i.Step}
}

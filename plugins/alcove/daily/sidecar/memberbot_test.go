package main

// A member's own bot taking the organisation's code Issues, through the
// real sidecar: a scripted Alcove (this file, with the bots capability), a
// stand-in cloister plugin on the real org link, and testdata/
// memberbot-engine.mjs as every bot's engine (the org Index calling
// task.launch/input/stop as the real engine does once a Ticket is started;
// a bot answering code.start as the real coding tasks do). Alcove sends a
// bot orgIssueRepos only while the organisation's policy lets members' bots
// take Issues (alcove_bots.member_bots_take_code_issues); the sidecar turns
// that into the Index's executor bot:<id> and runs the launch as the bot's
// card and coding task. Writes nothing outside the test's temp folders.
//
// Ways this could pass while the product is wrong, and what rules each out:
//   - the Index never hears of the bot, or hears of it before Alcove's list
//     came and never again: the org engine's latest executor list must
//     carry bot:gxqt-dev with its repos, and lose it when the policy goes
//     off, while a bot without repos is never in it;
//   - the card goes to org:code, or under the member's name, or without
//     the Issue: cards.create must be by org:index, assignee the bare bot
//     id, with the project and the resolved repository;
//   - the Issue's card reaches the bot as a card to think about (a Trigger)
//     instead of the coding task the Ticket's start already authorized: the
//     bot's engine must get code.start (direct, with the Issue) and no
//     Trigger when Alcove assigns it the card;
//   - the executors work without the bot's rules: the coding brief Alcove
//     is asked to start must carry the bot's persona and the path of its
//     skill, a copy that exists where its workers can read it, while the
//     coding bot's own briefs stay as the engine wrote them;
//   - the bot cannot deliver: its host must declare what the engine needs
//     before it calls the worktree methods (code or worktree; the scripted
//     engine refuses itself without, as runtime.ts callHost does) and pass
//     them on to Alcove (pr.status, worktree.publish), not refuse them;
//   - its chat changes: a bot without code_task among its tools must say
//     hello with the capabilities it has when the policy is off plus only
//     worktree (no code, so its code_task starts nothing), while one with the tool
//     gets code;
//   - another repository, a bot the policy does not let, a repository with
//     no code workspace here (the cloister plugin's words), or the policy
//     turned off reach a card: each launch must be refused with its reason
//     and make no card (the org Index records such a refusal as blocked,
//     daily-tools e2e/c-launch-refused.spec.ts);
//   - the Ticket's input and stop go to org:code (or nowhere): they must
//     reach the bot's engine as code.input/code.stop on the same card, also
//     after the policy went off while the Issue was under way, and the
//     rework must still be delivered then;
//   - an org-code.json written before members' bots took Issues no longer
//     loads, or its tasks lose their way: its task's stop must reach
//     org:code's engine;
//   - a coding task Alcove would not start (its fetch had no credential)
//     hands the Issue back unassigned, or says only that it ended: the
//     Ticket must get a report blocked (not failed, which Cloister takes
//     as handing the Issue back) whose text is Alcove's reason, with the
//     remote's user and token taken out.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	alcove "github.com/yiyiSmallti/precinct-dovetail/sdk/alcove-plugin-go"
	"github.com/yiyiSmallti/precinct-dovetail/sdk/alcove-plugin-go/jsonrpc"
)

type mbCard struct {
	By   string
	Card alcove.CardDraft
}

// mbAlcove is Alcove as the member's device runs it: the bots, the board,
// task.start and the worktree delivery.
type mbAlcove struct {
	t       *testing.T
	conn    *jsonrpc.Conn
	ctx     context.Context
	mu      sync.Mutex
	bots    []alcove.BotInfo
	cards   []mbCard
	starts  []alcove.TaskRequest
	calls   []string          // worktree delivery methods, in order
	refuse  map[string]string // card id → why task.start refuses the card's brief
	posts   []mbPost          // what the conversations and the task panel were shown
	updates []alcove.CardUpdate
	// The board's state of the cards (queued when unset), as cards.update
	// and the tests set it; a cancelled card keeps it, as in Alcove. extra
	// are cards on the board made before this run.
	states map[string]string
	extra  []alcove.BoardCard
	lists  int // cards.list calls answered
}

// mbPost is one bots.post, inbox.post or tasks.upsert: where it went (bot
// "" for the Index chat) and what.
type mbPost struct {
	Method string          `json:"method"`
	Bot    string          `json:"bot,omitempty"`
	Item   json.RawMessage `json:"item"`
}

func (a *mbAlcove) Request(_ context.Context, method string, raw json.RawMessage) (any, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	switch method {
	case "bots.list":
		return map[string]any{"bots": a.bots}, nil
	case "cards.create":
		var q struct {
			By   string           `json:"by"`
			Card alcove.CardDraft `json:"card"`
		}
		json.Unmarshal(raw, &q)
		a.cards = append(a.cards, mbCard{q.By, q.Card})
		card := alcove.BoardCard{ID: fmt.Sprintf("card-%d", len(a.cards)), Title: q.Card.Title, Body: q.Card.Body, Assignee: q.Card.Assignee,
			Origin: q.By, State: "queued", WorkspaceID: "ws-org", Project: q.Card.Project}
		// Alcove hands the new card to its assignee's brain.
		go a.conn.Call(a.ctx, "onCardAssigned", map[string]any{"card": card}, nil)
		return map[string]any{"card": card}, nil
	case "cards.update":
		var u alcove.CardUpdate
		json.Unmarshal(raw, &u)
		a.updates = append(a.updates, u)
		if u.State != "" && a.stateLocked(u.ID) != "cancelled" {
			a.setStateLocked(u.ID, u.State)
		}
		return map[string]any{"card": map[string]any{}}, nil
	case "cards.list":
		var q struct {
			Assignee string `json:"assignee"`
		}
		json.Unmarshal(raw, &q)
		out := []alcove.BoardCard{}
		for i, c := range a.cards {
			id := fmt.Sprintf("card-%d", i+1)
			if q.Assignee == "" || c.Card.Assignee == q.Assignee {
				out = append(out, alcove.BoardCard{ID: id, Title: c.Card.Title, Assignee: c.Card.Assignee, Origin: c.By, State: a.stateLocked(id),
					WorkspaceID: "ws-org", Project: c.Card.Project})
			}
		}
		for _, c := range a.extra {
			if q.Assignee == "" || c.Assignee == q.Assignee {
				c.State = a.stateLocked(c.ID)
				out = append(out, c)
			}
		}
		a.lists++
		return map[string]any{"cards": out}, nil
	case "task.start":
		var q alcove.TaskRequest
		json.Unmarshal(raw, &q)
		a.starts = append(a.starts, q)
		if why := a.refuse[q.CardID]; why != "" {
			return alcove.TaskStart{Reason: why}, nil
		}
		return alcove.TaskStart{Accepted: true, WorkspaceID: "ws-org", SessionID: "sess-" + q.ID}, nil
	case "worktree.commit", "worktree.publish", "worktree.restore", "pr.status":
		a.calls = append(a.calls, method)
		return map[string]any{"ok": true}, nil
	case "runtime.providers":
		return alcove.RuntimeProvidersResult{LocalEnabled: true, Providers: []alcove.RuntimeProviderInfo{
			{Kind: "claude-code", Title: "Claude Code", Mode: "managed", Ready: true}}}, nil
	case "workspace.list":
		return []map[string]string{{"id": "ws-org", "name": "gxqt-web", "owner": "cloister"}}, nil
	case "bots.post":
		var q struct {
			Bot  string          `json:"bot"`
			Item json.RawMessage `json:"item"`
		}
		json.Unmarshal(raw, &q)
		a.posts = append(a.posts, mbPost{method, q.Bot, q.Item})
		return struct{}{}, nil
	case "inbox.post", "tasks.upsert":
		a.posts = append(a.posts, mbPost{Method: method, Item: slices.Clone(raw)})
		return struct{}{}, nil
	case "tasks.remove", "session.prompt", "session.cancel", "log":
		return struct{}{}, nil
	}
	return nil, jsonrpc.Errorf(jsonrpc.CodeMethodNotFound, "%s", method)
}

func (a *mbAlcove) Notify(string, json.RawMessage) {}

func (a *mbAlcove) stateLocked(card string) string {
	if s := a.states[card]; s != "" {
		return s
	}
	return "queued"
}

func (a *mbAlcove) setStateLocked(card, state string) {
	if a.states == nil {
		a.states = map[string]string{}
	}
	a.states[card] = state
}

func (a *mbAlcove) listed() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.lists
}

// setCardState is what the board shows of card from now on (the person
// cancelled it, Alcove placed it again or paused it).
func (a *mbAlcove) setCardState(card, state string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.setStateLocked(card, state)
}

func (a *mbAlcove) setBots(list []alcove.BotInfo) {
	a.mu.Lock()
	a.bots = list
	a.mu.Unlock()
}

func (a *mbAlcove) snapshot() ([]mbCard, []alcove.TaskRequest, []string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.cards), slices.Clone(a.starts), slices.Clone(a.calls)
}

// start runs the sidecar with every Alcove capability the daily plugin
// asks for that this needs; stop shuts it down as Alcove does.
func (a *mbAlcove) start() (stop func()) {
	a.t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		a.t.Fatal(err)
	}
	a.t.Setenv("ALCOVE_NODE", node)
	entry, err := filepath.Abs("testdata/memberbot-engine.mjs")
	if err != nil {
		a.t.Fatal(err)
	}
	toPlugin, alcoveOut := io.Pipe()
	alcoveIn, fromPlugin := io.Pipe()
	p := &plugin{engineEntry: entry}
	done := make(chan struct{})
	go func() {
		alcove.ServeStream(a.ctx, toPlugin, fromPlugin, p)
		p.stop()
		fromPlugin.Close()
		close(done)
	}()
	a.conn = jsonrpc.New(alcoveIn, alcoveOut, a)
	go a.conn.Serve(a.ctx)
	var ready alcove.Ready
	if err := a.conn.Call(a.ctx, "hello", alcove.Hello{Protocol: 1, AlcoveVersion: "0.1.0", GrantedCaps: []string{"settings_page", "inbox",
		"runtime_launch_hook", "background", "workspace_hook", "workspace_task", "task_source", "bots"}}, &ready); err != nil || ready.Name != Name {
		a.t.Fatalf("hello: %v %+v", err, ready)
	}
	return func() {
		a.conn.Call(a.ctx, "shutdown", struct{}{}, nil)
		<-done
		alcoveOut.Close()
	}
}

// mbCloister is the cloister plugin's end of the org link: the lease is
// here, Issues resolve to their repository and the org workspace.
type mbCloister struct {
	t     *testing.T
	conn  *jsonrpc.Conn
	mu    sync.Mutex
	repos map[string]string // issue id → repository
	bare  map[string]bool   // issues whose repository has no code workspace here
	asked []string          // issues resolved
}

func (c *mbCloister) Request(_ context.Context, method string, raw json.RawMessage) (any, error) {
	switch method {
	case "org.project.task.resolve":
		var q struct {
			IssueID string `json:"issueId"`
		}
		json.Unmarshal(raw, &q)
		c.mu.Lock()
		defer c.mu.Unlock()
		c.asked = append(c.asked, q.IssueID)
		if c.bare[q.IssueID] {
			// As the cloister plugin's resolveRepo answers it.
			return map[string]string{"repo": c.repos[q.IssueID], "reason": "仓库 " + c.repos[q.IssueID] + " 还没有对应本机的工作区：请在连廊设置的「组织工作区」里把它的一份 clone 设为这个仓库的代码工作区"}, nil
		}
		return map[string]string{"repo": c.repos[q.IssueID], "workspaceId": "ws-org"}, nil
	case "org.turn_done", "org.send":
		return map[string]any{"ok": true, "status": "sent"}, nil
	}
	return nil, jsonrpc.Errorf(jsonrpc.CodeMethodNotFound, "%s", method)
}

func (c *mbCloister) Notify(string, json.RawMessage) {}

func (c *mbCloister) resolved() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.asked)
}

// dialCloister opens the org link the org bot's host published and takes
// the lease.
func dialCloister(t *testing.T, ctx context.Context, data string, repos map[string]string) *mbCloister {
	t.Helper()
	var link struct{ Protocol, Endpoint, Token string }
	waitUntilT(t, "the org link", func() bool {
		b, err := os.ReadFile(filepath.Join(data, OrgBotDir, "org-link.json"))
		return err == nil && json.Unmarshal(b, &link) == nil && link.Endpoint != ""
	})
	nc, err := net.Dial("unix", link.Endpoint)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { nc.Close() })
	c := &mbCloister{t: t, repos: repos}
	c.conn = jsonrpc.New(nc, nc, c)
	go c.conn.Serve(ctx)
	if err := c.conn.Call(ctx, "org.hello", map[string]string{"protocol": link.Protocol, "token": link.Token}, nil); err != nil {
		t.Fatal(err)
	}
	if err := c.conn.Call(ctx, "org.primary", map[string]any{"active": true, "member": "bob"}, nil); err != nil {
		t.Fatal(err)
	}
	return c
}

// script has the org Index call its host with method and params, as an org
// turn the cloister plugin delivers.
func (c *mbCloister) script(ctx context.Context, id, method string, params any) {
	c.t.Helper()
	trigger := map[string]any{"id": id, "source": "org", "threads": []any{map[string]string{"source": "org", "id": "g-" + id}},
		"actor": map[string]string{"source": "org", "id": "bob"}, "human": true, "at": time.Now().UTC().Format(time.RFC3339), "text": "script " + id,
		"meta": map[string]any{"script": map[string]any{"method": method, "params": params}}}
	if err := c.conn.Call(ctx, "org.deliver", map[string]any{"trigger": trigger, "turn_id": "turn-" + id}, nil); err != nil {
		c.t.Fatalf("org.deliver %s: %v", id, err)
	}
}

// launchParams is the org Index's task.launch of a started code Issue's Ticket.
func launchParams(task, ticket, issue, executor string) map[string]any {
	return map[string]any{"taskId": task, "ticketId": ticket, "assignmentId": task, "origin": "project", "triggerId": "trig-" + issue,
		"title": "修好 " + issue + " 的导航栏", "executor": executor,
		"prompt":  fmt.Sprintf(`{"title":"修好导航栏","assignment":"窄屏下导航栏折叠","trigger":{"issue":%q}}`, issue),
		"project": map[string]any{"projectId": "p1", "issueId": issue, "generation": 1, "deliverable": "code"}}
}

type engineEvent struct {
	Event        string            `json:"event"`
	Capabilities []string          `json:"capabilities"`
	Executors    []json.RawMessage `json:"executors"`
	Method       string            `json:"method"`
	Params       json.RawMessage   `json:"params"`
	Answer       json.RawMessage   `json:"answer"`
	Error        *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
	Trigger *struct {
		ID string `json:"id"`
	} `json:"trigger"`
}

func engineLog(dir string) []engineEvent {
	b, _ := os.ReadFile(filepath.Join(dir, "engine-log.jsonl"))
	var out []engineEvent
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		var e engineEvent
		if json.Unmarshal([]byte(line), &e) == nil && e.Event != "" {
			out = append(out, e)
		}
	}
	return out
}

// find is the first event of dir's engine that ok takes, waiting for it.
func find(t *testing.T, what, dir string, ok func(engineEvent) bool) engineEvent {
	t.Helper()
	var got engineEvent
	waitUntilT(t, what, func() bool {
		for _, e := range engineLog(dir) {
			if ok(e) {
				got = e
				return true
			}
		}
		return false
	})
	return got
}

// answered is the org Index's call of method on task, once answered.
func answered(t *testing.T, dir, method, task string) engineEvent {
	t.Helper()
	return find(t, method+" "+task+" answered", dir, func(e engineEvent) bool {
		var p struct {
			TaskID string `json:"taskId"`
		}
		json.Unmarshal(e.Params, &p)
		return e.Event == "call" && e.Method == method && p.TaskID == task
	})
}

// executors is the org Index's latest executor list: hello's, or the last
// executors.changed.
func executors(dir string) (string, bool) {
	var last []json.RawMessage
	seen := false
	for _, e := range engineLog(dir) {
		if e.Event == "hello" || e.Event == "executors.changed" {
			last, seen = e.Executors, true
		}
	}
	var ids []string
	for _, raw := range last {
		var x struct {
			ID    string   `json:"id"`
			Label string   `json:"label"`
			Kind  string   `json:"kind"`
			Repos []string `json:"repos"`
		}
		json.Unmarshal(raw, &x)
		s := x.ID
		if x.ID != "code" && x.Kind == "bot" {
			s += "(" + x.Label + " " + strings.Join(x.Repos, ",") + ")"
		}
		ids = append(ids, s)
	}
	return strings.Join(ids, " "), seen
}

func hello(t *testing.T, what, dir string) []string {
	t.Helper()
	caps := find(t, what+" hello", dir, func(e engineEvent) bool { return e.Event == "hello" }).Capabilities
	slices.Sort(caps)
	return caps
}

func waitUntilT(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func botInput(t *testing.T, a *mbAlcove, bot, id, text string) {
	t.Helper()
	if err := a.conn.Call(a.ctx, "onBotInput", alcove.BotInput{Bot: bot, ID: id, Text: text, TS: time.Now().UTC().Format(time.RFC3339)}, nil); err != nil {
		t.Fatalf("onBotInput %s: %v", bot, err)
	}
}

func TestMemberBotTakesOrgIssues(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not installed")
	}
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in cloister dials the org link as a Unix socket")
	}
	persona := "你是阿桂，主人的 GXQT 开发助手。"
	// One run per policy: off (the bot as it is today, and an org-code.json
	// from before members' bots), then on.
	var offCaps []string
	t.Run("policy off", func(t *testing.T) {
		data := t.TempDir()
		t.Setenv("ALCOVE_DATA_DIR", data)
		t.Setenv("PRECINCT_DAILY_IDLE_AFTER", "1m")
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		orgCodeDir, aguiDir := filepath.Join(data, OrgBotDir, "bots", "code"), filepath.Join(data, "bots", "gxqt-dev")
		for _, d := range []string{orgCodeDir, aguiDir} {
			os.MkdirAll(d, 0o700)
		}
		// Written by alpha.42: a task of org:code's, without "bot".
		old := `{"tasks":{"old-a":{"taskId":"old-a","ticketId":"old-t","cardId":"card-old","project":{"projectId":"p1","issueId":"i0","generation":1,"repo":"acme/app","ticketId":"old-t","taskId":"old-a"},"launched":true,"at":"2026-12-17T08:00:00Z","title":"旧 Issue","brief":"旧 Issue"}}}`
		if err := os.WriteFile(filepath.Join(data, "org-code.json"), []byte(old), 0o600); err != nil {
			t.Fatal(err)
		}
		a := &mbAlcove{t: t, ctx: ctx, bots: []alcove.BotInfo{
			{ID: "org:code", Name: "编码", Source: "org", Org: true, Coding: true, Dir: orgCodeDir, Persona: "编码"},
			{ID: "gxqt-dev", Name: "阿桂", Source: "self", Dir: aguiDir, Persona: persona, Tools: []string{"web_search", "card_*"}, Executors: []string{"claude-code"}},
		}}
		stop := a.start()
		defer stop()
		c := dialCloister(t, ctx, data, map[string]string{"i1": "acme/gxqt-web"})
		orgDir := filepath.Join(data, OrgBotDir)

		// The Index's executors: org:code's, no member's bot.
		c.script(ctx, "s1", "task.launch", launchParams("a1", "t1", "i1", "bot:gxqt-dev"))
		res := answered(t, orgDir, "task.launch", "a1")
		waitUntilT(t, "the org Index's executors", func() bool { list, ok := executors(orgDir); return ok && strings.Contains(list, "code") })
		if list, _ := executors(orgDir); strings.Contains(list, "bot:") {
			t.Fatalf("executors with the policy off: %s", list)
		}
		// A launch naming the bot anyway is refused before anything is asked or made.
		if !strings.Contains(string(res.Answer), `"accepted":false`) || !strings.Contains(string(res.Answer), "现在不能接组织的代码 Issue") {
			t.Fatalf("launch to a bot the policy does not let: %s", res.Answer)
		}
		if cards, _, _ := a.snapshot(); len(cards) != 0 || len(c.resolved()) != 0 {
			t.Fatalf("refused launch made cards %+v, resolved %v", cards, c.resolved())
		}

		// The old task loads and its Ticket's input and stop reach org:code.
		c.script(ctx, "s2", "task.input", map[string]any{"taskId": "old-a", "inputId": "in-old", "text": "评审：再改一下"})
		if got := answered(t, orgDir, "task.input", "old-a"); !strings.Contains(string(got.Answer), `"delivered":true`) {
			t.Fatalf("input of the old task: %s %+v", got.Answer, got.Error)
		}
		find(t, "org:code's code.input", orgCodeDir, func(e engineEvent) bool {
			return e.Event == "code.input" && strings.Contains(string(e.Params), `"cardId":"card-old"`)
		})
		c.script(ctx, "s3", "task.stop", map[string]any{"taskId": "old-a", "reason": "Issue 关了"})
		answered(t, orgDir, "task.stop", "old-a")
		find(t, "org:code's code.stop", orgCodeDir, func(e engineEvent) bool {
			return e.Event == "code.stop" && strings.Contains(string(e.Params), `"cardId":"card-old"`)
		})

		// The bot chats as it does today; what its engine is told is kept to compare.
		botInput(t, a, "gxqt-dev", "chat-1", "你好")
		offCaps = hello(t, "阿桂 (policy off)", aguiDir)
		if slices.Contains(offCaps, "code") {
			t.Fatalf("policy off: the bot has code: %v", offCaps)
		}
	})
	if t.Failed() {
		return
	}

	t.Run("policy on", func(t *testing.T) {
		data := t.TempDir()
		t.Setenv("ALCOVE_DATA_DIR", data)
		t.Setenv("PRECINCT_DAILY_IDLE_AFTER", "1m")
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		orgCodeDir, aguiDir, coderDir, plainDir := filepath.Join(data, OrgBotDir, "bots", "code"), filepath.Join(data, "bots", "gxqt-dev"),
			filepath.Join(data, "bots", "coder2"), filepath.Join(data, "bots", "plain")
		for _, d := range []string{orgCodeDir, coderDir, plainDir, filepath.Join(aguiDir, "skills", "gxqt-dev")} {
			os.MkdirAll(d, 0o700)
		}
		skill := "---\nname: gxqt-dev\ndescription: GXQT 项目的开发规范\n---\n\n分支、提交和测试按 GXQT 的规矩来。\n"
		if err := os.WriteFile(filepath.Join(aguiDir, "skills", "gxqt-dev", "SKILL.md"), []byte(skill), 0o600); err != nil {
			t.Fatal(err)
		}
		agui := alcove.BotInfo{ID: "gxqt-dev", Name: "阿桂", Source: "self", Dir: aguiDir, Persona: persona,
			Tools: []string{"web_search", "card_*"}, Executors: []string{"claude-code"}, OrgIssueRepos: []string{"gxqt*"}}
		list := []alcove.BotInfo{
			{ID: "org:code", Name: "编码", Source: "org", Org: true, Coding: true, Dir: orgCodeDir, Persona: "编码"},
			agui,
			// The positive control: a bot whose bot.json has code_task gets the tool.
			{ID: "coder2", Name: "二号", Source: "self", Dir: coderDir, Persona: "二号", Tools: []string{"code_task"}, OrgIssueRepos: []string{"acme/tools"}},
			{ID: "plain", Name: "普通", Source: "self", Dir: plainDir, Persona: "普通"},
		}
		// The third card's brief is refused as Alcove refuses a fetch
		// without the member's credential (worktree.RemoteBase).
		token := "tok-0123456789abcdef"
		a := &mbAlcove{t: t, ctx: ctx, bots: list, refuse: map[string]string{
			"card-3": "git fetch 失败：fatal: Authentication failed for 'https://lss:" + token + "@gitea.test/acme/gxqt-web.git/'"}}
		stop := a.start()
		defer stop()
		c := dialCloister(t, ctx, data, map[string]string{"i1": "acme/gxqt-web", "i2": "acme/app", "i4": "acme/app", "i5": "acme/gxqt-api", "i6": "acme/gxqt-web", "i7": "acme/gxqt-admin"})
		c.mu.Lock()
		c.bare = map[string]bool{"i7": true}
		c.mu.Unlock()
		orgDir := filepath.Join(data, OrgBotDir)

		// 1. The Index's executors carry the bot with its repositories.
		c.script(ctx, "s1", "task.launch", launchParams("a1", "t1", "i1", "bot:gxqt-dev"))
		want := "code bot:gxqt-dev(阿桂 gxqt*) bot:coder2(二号 acme/tools)"
		waitUntilT(t, "the bots among the org Index's executors", func() bool { l, _ := executors(orgDir); return strings.HasSuffix(l, want) })
		if l, _ := executors(orgDir); strings.Contains(l, "plain") {
			t.Fatalf("a bot without repositories is an executor: %s", l)
		}

		// 2. The launch is the bot's card, and its coding task with the Issue.
		if res := answered(t, orgDir, "task.launch", "a1"); string(res.Answer) != `{"accepted":true}` {
			t.Fatalf("launch to the bot: %s %+v", res.Answer, res.Error)
		}
		cards, _, _ := a.snapshot()
		if len(cards) != 1 {
			t.Fatalf("cards %+v", cards)
		}
		card := cards[0]
		p := card.Card.Project
		if card.By != "org:index" || card.Card.Assignee != "gxqt-dev" || p == nil ||
			*p != (alcove.CodeDeliveryProject{ProjectID: "p1", IssueID: "i1", Generation: 1, Repo: "acme/gxqt-web", TicketID: "t1", TaskID: "a1"}) {
			t.Fatalf("card %+v project %+v", card, p)
		}
		start := find(t, "阿桂's code.start", aguiDir, func(e engineEvent) bool { return e.Event == "code.start" })
		var cs struct {
			CardID string `json:"cardId"`
			Direct bool   `json:"direct"`
			Actor  struct{ Source, ID string }
			Issue  map[string]any `json:"issue"`
		}
		json.Unmarshal(start.Params, &cs)
		if cs.CardID != "card-1" || !cs.Direct || cs.Actor.Source != "org" || cs.Issue["repo"] != "acme/gxqt-web" || cs.Issue["issueId"] != "i1" {
			t.Fatalf("code.start %s", start.Params)
		}
		// Alcove assigned it the card: held, not a Trigger to think about.
		time.Sleep(300 * time.Millisecond)
		for _, e := range engineLog(aguiDir) {
			if e.Event == "deliver" {
				t.Fatalf("the Issue's card reached the bot as a Trigger: %+v", e.Trigger)
			}
		}

		// 3. Its executors are briefed with the bot's rules and skill.
		var brief alcove.TaskRequest
		waitUntilT(t, "the coding brief's task.start", func() bool {
			_, starts, _ := a.snapshot()
			for _, s := range starts {
				if s.CardID == "card-1" {
					brief = s
					return true
				}
			}
			return false
		})
		copied := filepath.Join(data, BotSkillsDir, "gxqt-dev", "gxqt-dev", "SKILL.md")
		for _, part := range []string{"/poteto-mode", "## 派活的 bot 的设定", persona, "## 它的技能", "gxqt-dev：GXQT 项目的开发规范", copied} {
			if !strings.Contains(brief.Prompt, part) {
				t.Fatalf("the brief lacks %q:\n%s", part, brief.Prompt)
			}
		}
		if brief.Bot != "gxqt-dev" || !strings.HasPrefix(brief.Prompt, "/poteto-mode") {
			t.Fatalf("brief %+v", brief)
		}
		if b, err := os.ReadFile(copied); err != nil || string(b) != skill {
			t.Fatalf("the skill its workers read: %q %v", b, err)
		}
		// Its host delivers: the worktree methods reach Alcove.
		if got := answered(t, aguiDir, "pr.status", ""); got.Error != nil {
			t.Fatalf("pr.status from the bot: %+v", got.Error)
		}

		// 4. Its chat: the capabilities it has with the policy off plus
		// worktree (its Issues' delivery, and a code_task that answers for
		// them but starts nothing); the bot with code_task gets code.
		onCaps := append(slices.Clone(offCaps), "worktree")
		slices.Sort(onCaps)
		if caps := hello(t, "阿桂", aguiDir); !slices.Equal(caps, onCaps) {
			t.Fatalf("阿桂's capabilities with the policy on %v, off %v", caps, offCaps)
		}
		botInput(t, a, "coder2", "chat-2", "你好")
		if caps := hello(t, "二号", coderDir); !slices.Contains(caps, "code") {
			t.Fatalf("a bot with code_task: %v", caps)
		}

		// 5. Refused: another repository (after resolving it), a bot the
		// policy does not let (before); neither makes a card.
		c.script(ctx, "s2", "task.launch", launchParams("a2", "t2", "i2", "bot:gxqt-dev"))
		if res := answered(t, orgDir, "task.launch", "a2"); !strings.Contains(string(res.Answer), "只接仓库符合 gxqt* 的代码 Issue，这个 Issue 的仓库是 acme/app") {
			t.Fatalf("another repository: %s", res.Answer)
		}
		c.script(ctx, "s3", "task.launch", launchParams("a3", "t3", "i3", "bot:plain"))
		if res := answered(t, orgDir, "task.launch", "a3"); !strings.Contains(string(res.Answer), "「普通」现在不能接组织的代码 Issue") {
			t.Fatalf("a bot without repositories: %s", res.Answer)
		}
		// A repository with no code workspace here: the cloister plugin's
		// words reach the Index as the launch's reason.
		c.script(ctx, "s3b", "task.launch", launchParams("a7", "t7", "i7", "bot:gxqt-dev"))
		if res := answered(t, orgDir, "task.launch", "a7"); string(res.Answer) != `{"accepted":false,"reason":"仓库 acme/gxqt-admin 还没有对应本机的工作区：请在连廊设置的「组织工作区」里把它的一份 clone 设为这个仓库的代码工作区"}` {
			t.Fatalf("a repository without a code workspace: %s", res.Answer)
		}
		if cards, _, _ := a.snapshot(); len(cards) != 1 || slices.Contains(c.resolved(), "i3") {
			t.Fatalf("refused launches: cards %+v resolved %v", cards, c.resolved())
		}

		// 6. The coding bot's own Issues are as before: its card, and its
		// briefs without a persona of the member's.
		c.script(ctx, "s4", "task.launch", launchParams("a4", "t4", "i4", "code"))
		if res := answered(t, orgDir, "task.launch", "a4"); string(res.Answer) != `{"accepted":true}` {
			t.Fatalf("launch to code: %s", res.Answer)
		}
		if cards, _, _ := a.snapshot(); len(cards) != 2 || cards[1].Card.Assignee != "org:code" {
			t.Fatalf("org:code's card %+v", cards)
		}
		waitUntilT(t, "org:code's brief", func() bool {
			_, starts, _ := a.snapshot()
			for _, s := range starts {
				if s.CardID == "card-2" {
					brief = s
					return true
				}
			}
			return false
		})
		if strings.Contains(brief.Prompt, "## 派活的 bot 的设定") || strings.Contains(brief.Prompt, "## 它的技能") {
			t.Fatalf("org:code's brief got rules:\n%s", brief.Prompt)
		}

		// 6b. Alcove does not start the bot's next coding task (no
		// credential for the fetch): the Ticket is blocked with Alcove's
		// reason, so the Issue keeps its assignee and can be retried.
		c.script(ctx, "s4b", "task.launch", launchParams("a6", "t6", "i6", "bot:gxqt-dev"))
		if res := answered(t, orgDir, "task.launch", "a6"); string(res.Answer) != `{"accepted":true}` {
			t.Fatalf("launch of i6: %s %+v", res.Answer, res.Error)
		}
		if cards, _, _ := a.snapshot(); len(cards) != 3 || cards[2].Card.Assignee != "gxqt-dev" {
			t.Fatalf("i6's card %+v", cards)
		}
		var report string
		waitUntilT(t, "i6's report to the Ticket", func() bool {
			b, _ := os.ReadFile(filepath.Join(orgDir, "engine-log.jsonl"))
			for _, line := range strings.Split(string(b), "\n") {
				if strings.Contains(line, `"event":"task.update"`) && strings.Contains(line, `"a6"`) {
					report = line
					return true
				}
			}
			return false
		})
		for _, part := range []string{`"kind":"report"`, `"state":"blocked"`, `"final":false`, "Authentication failed for 'https://***@gitea.test/acme/gxqt-web.git/'"} {
			if !strings.Contains(report, part) {
				t.Fatalf("i6's report lacks %s: %s", part, report)
			}
		}
		if strings.Contains(report, token) || strings.Contains(report, `"kind":"failed"`) {
			t.Fatalf("i6's report: %s", report)
		}

		// 7. The policy goes off while the Issue is under way: the Index
		// loses the executor and new launches are refused, but the
		// review's rework still reaches the same card and is delivered,
		// and the Ticket's stop ends it.
		agui.OrgIssueRepos = nil
		off := slices.Clone(list)
		off[1] = agui
		a.setBots(off)
		if err := a.conn.Notify("onBotsChanged", map[string]any{"bots": off}); err != nil {
			t.Fatal(err)
		}
		waitUntilT(t, "the executor gone", func() bool { l, _ := executors(orgDir); return !strings.Contains(l, "gxqt-dev") })
		c.script(ctx, "s5", "task.launch", launchParams("a5", "t5", "i5", "bot:gxqt-dev"))
		if res := answered(t, orgDir, "task.launch", "a5"); !strings.Contains(string(res.Answer), "「阿桂」现在不能接组织的代码 Issue") {
			t.Fatalf("launch after the policy went off: %s", res.Answer)
		}
		c.script(ctx, "s6", "task.input", map[string]any{"taskId": "a1", "inputId": "review-1", "text": "评审：导航栏图标换成线性的"})
		if got := answered(t, orgDir, "task.input", "a1"); string(got.Answer) != `{"delivered":true}` {
			t.Fatalf("rework input: %s %+v", got.Answer, got.Error)
		}
		find(t, "阿桂's code.input", aguiDir, func(e engineEvent) bool {
			return e.Event == "code.input" && strings.Contains(string(e.Params), `"cardId":"card-1"`) && strings.Contains(string(e.Params), "线性")
		})
		publish := find(t, "the rework's publish", aguiDir, func(e engineEvent) bool { return e.Event == "call" && e.Method == "worktree.publish" })
		if publish.Error != nil {
			t.Fatalf("the rework could not be delivered after the policy went off: %+v", publish.Error)
		}
		if _, _, calls := a.snapshot(); !slices.Contains(calls, "worktree.publish") {
			t.Fatalf("worktree.publish did not reach Alcove: %v", calls)
		}
		// A person's review goes as their word; the failed CI Cloister relays
		// (the Index's card of a Trigger no person wrote, "human": false) goes
		// as the machine's, which the coding task takes as data and counts.
		if e := find(t, "the review's code.input", aguiDir, func(e engineEvent) bool {
			return e.Event == "code.input" && strings.Contains(string(e.Params), "线性")
		}); strings.Contains(string(e.Params), "automated") {
			t.Fatalf("a person's review went as automated: %s", e.Params)
		}
		ci, _ := json.Marshal(map[string]any{"trigger_id": "trg-ci-1", "from": "project", "thread": "project:issue:i1",
			"at": time.Now().UTC().Format(time.RFC3339), "text": "Gitea CI 检查失败，请修复后推送。", "human": false})
		c.script(ctx, "s6b", "task.input", map[string]any{"taskId": "a1", "inputId": "ci-1", "text": string(ci)})
		if got := find(t, "task.input ci-1 answered", orgDir, func(e engineEvent) bool {
			var p struct {
				InputID string `json:"inputId"`
			}
			json.Unmarshal(e.Params, &p)
			return e.Event == "call" && e.Method == "task.input" && p.InputID == "ci-1"
		}); string(got.Answer) != `{"delivered":true}` {
			t.Fatalf("CI input: %s %+v", got.Answer, got.Error)
		}
		find(t, "the failed CI's code.input, automated", aguiDir, func(e engineEvent) bool {
			var p struct {
				CardID    string `json:"cardId"`
				Text      string `json:"text"`
				Automated bool   `json:"automated"`
			}
			return e.Event == "code.input" && json.Unmarshal(e.Params, &p) == nil && p.CardID == "card-1" && p.Automated && p.Text == string(ci)
		})
		c.script(ctx, "s7", "task.stop", map[string]any{"taskId": "a1", "reason": "Issue 关了"})
		answered(t, orgDir, "task.stop", "a1")
		find(t, "阿桂's code.stop", aguiDir, func(e engineEvent) bool {
			return e.Event == "code.stop" && strings.Contains(string(e.Params), `"cardId":"card-1"`)
		})
		for _, e := range engineLog(orgCodeDir) {
			if e.Event == "code.input" || e.Event == "code.stop" {
				t.Fatalf("the bot's Ticket reached org:code: %+v", e)
			}
		}
	})
}

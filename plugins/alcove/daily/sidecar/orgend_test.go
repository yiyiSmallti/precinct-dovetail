package main

// An organisation Issue's card that ends on the host's side. 2026-12-20:
// the member cancelled 阿桂's card of an Issue in Alcove after its branch
// had gone to the Ticket; Alcove stopped the card (onCardStopped), the
// sidecar stopped the coding task by card, which by design never reports
// what became of the card, and the organisation Index's Ticket stayed under
// way: 连廊 kept the Issue in 待评审 and Alcove's task panel showed it
// running. Through the real sidecar, with memberbot_test.go's scripted
// Alcove (its board answers cards.list) and cloister, and testdata/
// memberbot-engine.mjs as the bots' engine.
//
// Ways this could pass while the product is wrong, and what rules each out:
//   - the cancel stops the coding task but never reaches the Ticket: the org
//     Index must get the task's failed event (id <task>:end) whose reason
//     says the member cancelled the card in Alcove;
//   - every onCardStopped is taken as an end, while Alcove also stops a card
//     it places again after a restart: a card the board still shows queued
//     gets no failed event, and coming back it resumes;
//   - an Issue the organisation stopped is reported failed back to it: its
//     card cancelled on the board after the organisation's stop gives none;
//   - an Issue waiting on the organisation's review (its pull request open,
//     the card waiting with review) is ended: no failed event, at the
//     sidecar's start or by the periodic check;
//   - the end goes out more than once (Alcove resends onCardStopped, the
//     periodic check and the next start look again): one failed event per
//     task over both runs;
//   - the leftover of before the fix (org-code.json's task waiting with its
//     compare link, the bot's host having stopped the card, the board
//     showing it cancelled) stays under way: the sidecar's start reports it;
//   - a cancel Alcove never tells the bot of (the card paused, so not handed
//     over and no onCardStopped; or cancelled before it was handed over)
//     stays under way: the next start, or the periodic check, reports it;
//   - a cancelled card the bot still holds keeps its coding task running:
//     the sidecar stops it by card;
//   - a card whose end was reported comes back to life: no code.resume for
//     it, at the next start either.

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	alcove "github.com/yiyiSmallti/precinct-dovetail/sdk/alcove-plugin-go"
)

// orgEvents counts the org Index's task.update of task whose event has
// all of parts.
func orgEvents(orgDir, task string, parts ...string) int {
	b, _ := os.ReadFile(filepath.Join(orgDir, "engine-log.jsonl"))
	n := 0
	for _, line := range strings.Split(string(b), "\n") {
		if !strings.Contains(line, `"event":"task.update"`) || !strings.Contains(line, `"taskId":"`+task+`"`) {
			continue
		}
		ok := true
		for _, p := range parts {
			ok = ok && strings.Contains(line, p)
		}
		if ok {
			n++
		}
	}
	return n
}

// prLaunch is a launch whose coding task opens its pull request and waits
// on the organisation's review (the scripted engine's [pr]).
func prLaunch(task, ticket, issue string) map[string]any {
	p := launchParams(task, ticket, issue, "bot:gxqt-dev")
	p["prompt"] = `{"title":"修好导航栏","assignment":"窄屏下导航栏折叠 [pr]","trigger":{"issue":"` + issue + `"}}`
	return p
}

func TestOrgIssueCardEndsOnHost(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not installed")
	}
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in cloister dials the org link as a Unix socket")
	}
	defer func(s, r time.Duration) { orgSettleEvery, orgRetryEvery = s, r }(orgSettleEvery, orgRetryEvery)
	orgRetryEvery = 200 * time.Millisecond // the events kept while the org link came up go soon
	data := t.TempDir()
	t.Setenv("ALCOVE_DATA_DIR", data)
	t.Setenv("PRECINCT_DAILY_IDLE_AFTER", "1m")
	orgCodeDir, aguiDir := filepath.Join(data, OrgBotDir, "bots", "code"), filepath.Join(data, "bots", "gxqt-dev")
	for _, d := range []string{orgCodeDir, aguiDir} {
		os.MkdirAll(d, 0o700)
	}
	// As the sidecar of 2026-12-20 left 阿桂's cancelled card: its task
	// waiting with the compare link it reported, the bot's host having
	// stopped the card (round 3), the board showing it cancelled.
	compare := "https://forge.example/acme/gxqt-web/compare/main...issue-i9-g3"
	legacy := `{"tasks":{"a9":{"bot":"gxqt-dev","taskId":"a9","ticketId":"t9","cardId":"card-legacy","project":{"projectId":"p1","issueId":"i9","generation":3,"repo":"acme/gxqt-web","ticketId":"t9","taskId":"a9"},` +
		`"last":"waiting\u0000已推到 issue-i9-g3，没能自动开 PR：` + compare + `\u0000` + compare + `","reports":7,"launched":true,"at":"2026-12-18T11:32:31Z","title":"修好 i9 的导航栏","brief":"窄屏下导航栏折叠"}}}`
	if err := os.WriteFile(filepath.Join(data, "org-code.json"), []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(aguiDir, "alcove-daily-host.json"), []byte(`{"boardCards":{"card-legacy":{"round":3,"stopped":true,"at":"2026-12-19T14:38:40Z"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	board := []alcove.BoardCard{{ID: "card-legacy", Title: "修好 i9 的导航栏", Assignee: "gxqt-dev", Origin: "org:index", WorkspaceID: "ws-org",
		Project: &alcove.CodeDeliveryProject{ProjectID: "p1", IssueID: "i9", Generation: 3, Repo: "acme/gxqt-web", TicketID: "t9", TaskID: "a9"}}}
	bots := []alcove.BotInfo{
		{ID: "org:code", Name: "编码", Source: "org", Org: true, Coding: true, Dir: orgCodeDir, Persona: "编码"},
		{ID: "gxqt-dev", Name: "阿桂", Source: "self", Dir: aguiDir, Persona: "你是阿桂。", Tools: []string{"card_*"}, Executors: []string{"claude-code"}, OrgIssueRepos: []string{"gxqt*"}},
	}
	repos := map[string]string{}
	for _, i := range []string{"i1", "i2", "i3", "i4", "i5", "i6"} {
		repos[i] = "acme/gxqt-web"
	}
	orgDir := filepath.Join(data, OrgBotDir)
	failed := func(task string) int { return orgEvents(orgDir, task, `"kind":"failed"`) }
	launch := func(t *testing.T, c *mbCloister, ctx context.Context, step string, params map[string]any, card string) {
		t.Helper()
		task := params["taskId"].(string)
		c.script(ctx, step, "task.launch", params)
		if res := answered(t, orgDir, "task.launch", task); string(res.Answer) != `{"accepted":true}` {
			t.Fatalf("launch %s: %s %+v", task, res.Answer, res.Error)
		}
		find(t, card+"'s code.start", aguiDir, func(e engineEvent) bool {
			return e.Event == "code.start" && strings.Contains(string(e.Params), `"cardId":"`+card+`"`)
		})
	}
	stopCard := func(t *testing.T, a *mbAlcove, card, reason string) {
		t.Helper()
		if err := a.conn.Call(a.ctx, "onCardStopped", alcove.CardStopped{CardID: card, Bot: "gxqt-dev", Reason: reason}, nil); err != nil {
			t.Fatal(err)
		}
	}
	var cards []mbCard
	var states map[string]string

	t.Run("first run", func(t *testing.T) {
		orgSettleEvery = time.Hour // only the start and onCardStopped look at the board here
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		a := &mbAlcove{t: t, ctx: ctx, bots: bots, extra: board, states: map[string]string{"card-legacy": "cancelled"}}
		stop := a.start()
		defer stop()
		c := dialCloister(t, ctx, data, repos)

		// 1. The leftover: ended as the sidecar starts.
		if line := orgReport(t, orgDir, "a9", `"kind":"failed"`); !strings.Contains(line, `"id":"a9:end"`) || !strings.Contains(line, "取消") {
			t.Fatalf("the leftover's end: %s", line)
		}

		// 2. The pull request goes to the Ticket; then the member cancels the
		// card in Alcove, which stops it with the reason Alcove gives a cancel.
		launch(t, c, ctx, "s1", prLaunch("a1", "t1", "i1"), "card-1")
		if line := orgReport(t, orgDir, "a1", `"state":"ready"`); !strings.Contains(line, "/pulls/7") {
			t.Fatalf("a1's delivery: %s", line)
		}
		a.setCardState("card-1", "cancelled")
		stopCard(t, a, "card-1", "reassigned from gxqt-dev")
		stopped := find(t, "card-1's code.stop", aguiDir, func(e engineEvent) bool {
			return e.Event == "code.stop" && strings.Contains(string(e.Params), `"cardId":"card-1"`)
		})
		if !strings.Contains(string(stopped.Params), `"by":"card"`) {
			t.Fatalf("the host's stop of card-1: %s", stopped.Params)
		}
		line := orgReport(t, orgDir, "a1", `"kind":"failed"`)
		if !strings.Contains(line, `"id":"a1:end"`) || !strings.Contains(line, "成员在 Alcove 里取消了「阿桂」的这张卡片") {
			t.Fatalf("a1's end: %s", line)
		}
		stopCard(t, a, "card-1", "reassigned from gxqt-dev") // Alcove resends until answered

		// 3. Alcove restarts: the card stopped while the board shows it
		// queued, then placed with the bot again. Not an end.
		launch(t, c, ctx, "s2", launchParams("a2", "t2", "i2", "bot:gxqt-dev"), "card-2")
		stopCard(t, a, "card-2", "执行设备已不再持有这张卡片")
		if err := a.conn.Call(ctx, "onCardAssigned", map[string]any{"card": a.cardOf(2)}, nil); err != nil {
			t.Fatal(err)
		}
		find(t, "card-2's code.resume", aguiDir, func(e engineEvent) bool {
			return e.Event == "code.resume" && strings.Contains(string(e.Params), `"cardId":"card-2"`)
		})

		// 4. The organisation stops a Ticket; its card ends cancelled on the
		// board and is stopped. Nothing goes back to the organisation.
		launch(t, c, ctx, "s3", launchParams("a3", "t3", "i3", "bot:gxqt-dev"), "card-3")
		c.script(ctx, "s3stop", "task.stop", map[string]any{"taskId": "a3", "reason": "Issue 关了"})
		find(t, "card-3's code.stop by org", aguiDir, func(e engineEvent) bool {
			return e.Event == "code.stop" && strings.Contains(string(e.Params), `"cardId":"card-3"`) && strings.Contains(string(e.Params), `"by":"org"`)
		})
		a.setCardState("card-3", "cancelled")
		stopCard(t, a, "card-3", "reassigned from gxqt-dev")

		// 5. One waiting on the organisation's review, left as it is.
		launch(t, c, ctx, "s4", prLaunch("a4", "t4", "i4"), "card-4")
		orgReport(t, orgDir, "a4", `"state":"ready"`)

		// 6. One Alcove paused after failed tries (stopped, the board shows
		// it waiting), then the member cancels it: Alcove tells the bot
		// nothing, the card not being handed over.
		launch(t, c, ctx, "s5", launchParams("a5", "t5", "i5", "bot:gxqt-dev"), "card-5")
		a.setCardState("card-5", "waiting")
		looked := a.listed()
		stopCard(t, a, "card-5", "试了 3 次都没成，已暂停，等你处理")
		find(t, "card-5's code.stop", aguiDir, func(e engineEvent) bool {
			return e.Event == "code.stop" && strings.Contains(string(e.Params), `"cardId":"card-5"`)
		})
		waitUntilT(t, "the board looked at after card-5's stop", func() bool { return a.listed() > looked })
		a.setCardState("card-5", "cancelled")

		time.Sleep(time.Second)
		for task, want := range map[string]int{"a9": 1, "a1": 1, "a2": 0, "a3": 0, "a4": 0, "a5": 0} {
			if n := failed(task); n != want {
				t.Fatalf("%s: %d failed events, want %d", task, n, want)
			}
		}
		a.mu.Lock()
		cards, states = append([]mbCard(nil), a.cards...), a.states
		a.mu.Unlock()
	})
	if t.Failed() {
		return
	}

	t.Run("sidecar starts again", func(t *testing.T) {
		orgSettleEvery = 200 * time.Millisecond
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		a := &mbAlcove{t: t, ctx: ctx, bots: bots, extra: board, cards: cards, states: states}
		stop := a.start()
		defer stop()
		c := dialCloister(t, ctx, data, repos)

		// 1. The cancel Alcove never told of: ended as the sidecar starts.
		if line := orgReport(t, orgDir, "a5", `"kind":"failed"`); !strings.Contains(line, `"id":"a5:end"`) || !strings.Contains(line, "取消") {
			t.Fatalf("a5's end: %s", line)
		}

		// 2. A card cancelled before Alcove handed it over: the bot still
		// holds it. The periodic check ends the Ticket and stops the card.
		launch(t, c, ctx, "s6", launchParams("a6", "t6", "i6", "bot:gxqt-dev"), "card-6")
		a.setCardState("card-6", "cancelled")
		if line := orgReport(t, orgDir, "a6", `"kind":"failed"`); !strings.Contains(line, `"id":"a6:end"`) {
			t.Fatalf("a6's end: %s", line)
		}
		stopped := find(t, "card-6's code.stop", aguiDir, func(e engineEvent) bool {
			return e.Event == "code.stop" && strings.Contains(string(e.Params), `"cardId":"card-6"`)
		})
		if !strings.Contains(string(stopped.Params), `"by":"card"`) {
			t.Fatalf("the sidecar's stop of card-6: %s", stopped.Params)
		}

		// 3. Several periodic checks later: each end once, none for the
		// restarted, stopped or reviewed ones, none of the ended back.
		time.Sleep(time.Second)
		for task, want := range map[string]int{"a9": 1, "a1": 1, "a2": 0, "a3": 0, "a4": 0, "a5": 1, "a6": 1} {
			if n := failed(task); n != want {
				t.Fatalf("%s: %d failed events, want %d", task, n, want)
			}
		}
		for _, card := range []string{"card-legacy", "card-1", "card-3", "card-5", "card-6"} {
			if n := len(codeCalls(aguiDir, "code.resume", card)); n != 0 {
				t.Fatalf("%s ended and got %d code.resume", card, n)
			}
		}
		var org struct {
			Tasks map[string]orgCodeTask `json:"tasks"`
		}
		b, _ := os.ReadFile(filepath.Join(data, "org-code.json"))
		if err := json.Unmarshal(b, &org); err != nil {
			t.Fatal(err)
		}
		for id, task := range org.Tasks {
			if len(task.Outbox) > 0 {
				t.Fatalf("%s's events still wait: %v", id, task.Outbox)
			}
		}
	})
}

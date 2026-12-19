package main

// An organisation Issue's card that Alcove takes from its bot and gives
// back. 2026-12-18: Alcove hung and restarted, its scheduler found the
// card's hand on this device gone, stopped the card (onCardStopped, which
// stopped the coding task in its review) and placed it with the same bot
// two seconds later (onCardAssigned); nothing started the coding task again
// and the card stayed queued with the review's old question. Through the
// real sidecar, with memberbot_test.go's scripted Alcove and cloister and
// testdata/memberbot-engine.mjs as the bots' engine. What code.resume does
// to the coding task is the engine's half: daily-tools
// e2e/c-card-resume.spec.ts.
//
// Ways this could pass while the product is wrong, and what rules each out:
//   - the engine cannot tell the host's stop of the card from the person's
//     or the organisation's, and so which one to resume: code.stop must say
//     by card for onCardStopped and by org for the Ticket's stop;
//   - the card comes back and nothing starts its task again (the card is
//     only held, the start's call id is spent): the bot's engine must get
//     code.resume with the card's code.start parameters after the card's
//     second onCardAssigned;
//   - a card an older sidecar adopted again without code.resume stays stuck
//     after the upgrade: the sidecar starting must ask for it, from
//     org-code.json and the bot's host state as that sidecar left them;
//   - the resume is silent, or the old question stays: the engine's note
//     must reach Alcove's card (cards.update note, the card running with
//     its question cleared) and the Ticket as a progress report;
//   - an Issue the organisation stopped, or a card the person cancelled on
//     the board, comes back to life: neither may get code.resume, when
//     Alcove assigns the card again or when the sidecar starts;
//   - every start asks again, or never asks: a card already asked about for
//     its adoption is not asked again, a held card not asked about yet is.

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	alcove "github.com/yiyiSmallti/precinct-dovetail/sdk/alcove-plugin-go"
)

// cardOf is the board card Alcove made for the n-th cards.create (1-based).
func (a *mbAlcove) cardOf(n int) alcove.BoardCard {
	a.mu.Lock()
	defer a.mu.Unlock()
	c := a.cards[n-1]
	return alcove.BoardCard{ID: fmt.Sprintf("card-%d", n), Title: c.Card.Title, Body: c.Card.Body, Assignee: c.Card.Assignee, Origin: c.By,
		State: "queued", WorkspaceID: "ws-org", Project: c.Card.Project}
}

func (a *mbAlcove) cardUpdates(card string) []alcove.CardUpdate {
	a.mu.Lock()
	defer a.mu.Unlock()
	var out []alcove.CardUpdate
	for _, u := range a.updates {
		if u.ID == card {
			out = append(out, u)
		}
	}
	return out
}

// codeCalls are dir's engine's code.<method> events for card, in order.
func codeCalls(dir, method, card string) []engineEvent {
	var out []engineEvent
	for _, e := range engineLog(dir) {
		var p struct {
			CardID string `json:"cardId"`
		}
		json.Unmarshal(e.Params, &p)
		if e.Event == method && p.CardID == card {
			out = append(out, e)
		}
	}
	return out
}

// orgReport is the organisation Index's task.update of task whose event
// has all of parts, waiting for it.
func orgReport(t *testing.T, orgDir, task string, parts ...string) string {
	t.Helper()
	var got string
	waitUntilT(t, task+"'s report "+strings.Join(parts, " "), func() bool {
		b, _ := os.ReadFile(filepath.Join(orgDir, "engine-log.jsonl"))
		for _, line := range strings.Split(string(b), "\n") {
			if !strings.Contains(line, `"event":"task.update"`) || !strings.Contains(line, `"taskId":"`+task+`"`) {
				continue
			}
			ok := true
			for _, p := range parts {
				ok = ok && strings.Contains(line, p)
			}
			if ok {
				got = line
				return true
			}
		}
		return false
	})
	return got
}

func TestOrgIssueCardResumes(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not installed")
	}
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in cloister dials the org link as a Unix socket")
	}
	data := t.TempDir()
	t.Setenv("ALCOVE_DATA_DIR", data)
	t.Setenv("PRECINCT_DAILY_IDLE_AFTER", "1m")
	orgCodeDir, aguiDir := filepath.Join(data, OrgBotDir, "bots", "code"), filepath.Join(data, "bots", "gxqt-dev")
	for _, d := range []string{orgCodeDir, aguiDir} {
		os.MkdirAll(d, 0o700)
	}
	// As the sidecar of 2026-12-18 05:40 left 阿桂's card: adopted again in
	// round 1 with no code.resume, the Ticket still waiting on the review's
	// failure.
	legacy := `{"tasks":{"a9":{"bot":"gxqt-dev","taskId":"a9","ticketId":"t9","cardId":"card-legacy","project":{"projectId":"p1","issueId":"i9","generation":1,"repo":"acme/gxqt-web","ticketId":"t9","taskId":"a9"},` +
		`"last":"waiting\u0000审查执行者的任务失败了：401\u0000","reports":1,"launched":true,"at":"2026-12-18T03:00:00Z","title":"修好 i9 的导航栏","brief":"窄屏下导航栏折叠"}}}`
	if err := os.WriteFile(filepath.Join(data, "org-code.json"), []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(aguiDir, "alcove-daily-host.json"), []byte(`{"boardCards":{"card-legacy":{"round":1,"at":"2026-12-18T05:40:02Z"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	bots := []alcove.BotInfo{
		{ID: "org:code", Name: "编码", Source: "org", Org: true, Coding: true, Dir: orgCodeDir, Persona: "编码"},
		{ID: "gxqt-dev", Name: "阿桂", Source: "self", Dir: aguiDir, Persona: "你是阿桂。", Tools: []string{"card_*"}, Executors: []string{"claude-code"}, OrgIssueRepos: []string{"gxqt*"}},
	}
	repos := map[string]string{"i1": "acme/gxqt-web", "i2": "acme/gxqt-web", "i3": "acme/gxqt-web", "i4": "acme/gxqt-web"}
	orgDir := filepath.Join(data, OrgBotDir)
	var resumedFirst []string

	t.Run("first run", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		a := &mbAlcove{t: t, ctx: ctx, bots: bots}
		stop := a.start()
		defer stop()
		c := dialCloister(t, ctx, data, repos)

		// 1. The stuck card is asked for as the sidecar starts, with the
		// card's start: the engine starts a task if the card never had one.
		res := find(t, "the stuck card's code.resume", aguiDir, func(e engineEvent) bool {
			return e.Event == "code.resume" && strings.Contains(string(e.Params), `"cardId":"card-legacy"`)
		})
		var p struct {
			Goal   string            `json:"goal"`
			Direct bool              `json:"direct"`
			Actor  map[string]string `json:"actor"`
			Issue  map[string]any    `json:"issue"`
		}
		json.Unmarshal(res.Params, &p)
		if p.Goal != "窄屏下导航栏折叠" || !p.Direct || p.Actor["source"] != "org" || p.Actor["id"] != "t9" || p.Issue["issueId"] != "i9" || p.Issue["repo"] != "acme/gxqt-web" {
			t.Fatalf("the stuck card's code.resume: %s", res.Params)
		}
		var legacyNote alcove.CardUpdate
		waitUntilT(t, "the stuck card's note", func() bool {
			for _, u := range a.cardUpdates("card-legacy") {
				if strings.Contains(u.Note, "Alcove 重启后接着做") {
					legacyNote = u
					return true
				}
			}
			return false
		})
		if legacyNote.State != "running" || legacyNote.Question == nil || *legacyNote.Question != "" {
			t.Fatalf("the stuck card after it went on: %+v", legacyNote)
		}

		// 2. Alcove restarts: the card's hand is gone, the card stopped and
		// placed with the same bot again.
		c.script(ctx, "s1", "task.launch", launchParams("a1", "t1", "i1", "bot:gxqt-dev"))
		if res := answered(t, orgDir, "task.launch", "a1"); string(res.Answer) != `{"accepted":true}` {
			t.Fatalf("launch a1: %s %+v", res.Answer, res.Error)
		}
		find(t, "card-1's code.start", aguiDir, func(e engineEvent) bool {
			return e.Event == "code.start" && strings.Contains(string(e.Params), `"cardId":"card-1"`)
		})
		card1 := a.cardOf(1)
		if err := a.conn.Call(ctx, "onCardStopped", alcove.CardStopped{CardID: "card-1", Bot: "gxqt-dev", Reason: "执行设备已不再持有这张卡片"}, nil); err != nil {
			t.Fatal(err)
		}
		stopped := find(t, "card-1's code.stop", aguiDir, func(e engineEvent) bool {
			return e.Event == "code.stop" && strings.Contains(string(e.Params), `"cardId":"card-1"`)
		})
		if !strings.Contains(string(stopped.Params), `"by":"card"`) {
			t.Fatalf("the host's stop of the card: %s", stopped.Params)
		}
		if len(codeCalls(aguiDir, "code.resume", "card-1")) != 0 {
			t.Fatal("card-1 resumed before it came back")
		}
		if err := a.conn.Call(ctx, "onCardAssigned", map[string]any{"card": card1}, nil); err != nil {
			t.Fatal(err)
		}
		back := find(t, "card-1's code.resume", aguiDir, func(e engineEvent) bool {
			return e.Event == "code.resume" && strings.Contains(string(e.Params), `"cardId":"card-1"`)
		})
		var start, again map[string]any
		json.Unmarshal(codeCalls(aguiDir, "code.start", "card-1")[0].Params, &start)
		json.Unmarshal(back.Params, &again)
		if !reflect.DeepEqual(start, again) {
			t.Fatalf("code.resume %s is not the card's code.start %v", back.Params, start)
		}
		// Alcove resends a request until it is answered: the same adoption
		// is asked about once.
		if err := a.conn.Call(ctx, "onCardAssigned", map[string]any{"card": card1}, nil); err != nil {
			t.Fatal(err)
		}
		// The note went to the card and, as a progress report, to the Ticket.
		waitUntilT(t, "card-1's note", func() bool {
			return slices.ContainsFunc(a.cardUpdates("card-1"), func(u alcove.CardUpdate) bool { return strings.Contains(u.Note, "Alcove 重启后接着做") })
		})
		progress := orgReport(t, orgDir, "a1", `"state":"progress"`)
		if !strings.Contains(progress, "Alcove 重启后接着做") || !strings.Contains(progress, `"final":false`) {
			t.Fatalf("a1's progress: %s", progress)
		}
		// The stuck card's too, once the org link took it.
		if line := orgReport(t, orgDir, "a9", `"state":"progress"`); !strings.Contains(line, "Alcove 重启后接着做") {
			t.Fatalf("a9's progress: %s", line)
		}

		// 3. The organisation stops a Ticket: its card coming back starts nothing.
		c.script(ctx, "s2", "task.launch", launchParams("a2", "t2", "i2", "bot:gxqt-dev"))
		answered(t, orgDir, "task.launch", "a2")
		find(t, "card-2's code.start", aguiDir, func(e engineEvent) bool {
			return e.Event == "code.start" && strings.Contains(string(e.Params), `"cardId":"card-2"`)
		})
		c.script(ctx, "s3", "task.stop", map[string]any{"taskId": "a2", "reason": "Issue 关了"})
		orgStop := find(t, "card-2's code.stop", aguiDir, func(e engineEvent) bool {
			return e.Event == "code.stop" && strings.Contains(string(e.Params), `"cardId":"card-2"`)
		})
		if !strings.Contains(string(orgStop.Params), `"by":"org"`) {
			t.Fatalf("the organisation's stop: %s", orgStop.Params)
		}
		card2 := a.cardOf(2)
		if err := a.conn.Call(ctx, "onCardStopped", alcove.CardStopped{CardID: "card-2", Bot: "gxqt-dev", Reason: "执行设备已不再持有这张卡片"}, nil); err != nil {
			t.Fatal(err)
		}
		if err := a.conn.Call(ctx, "onCardAssigned", map[string]any{"card": card2}, nil); err != nil {
			t.Fatal(err)
		}

		// 4. The person cancels a card on the board: stopped by card, never
		// placed again.
		c.script(ctx, "s4", "task.launch", launchParams("a3", "t3", "i3", "bot:gxqt-dev"))
		answered(t, orgDir, "task.launch", "a3")
		find(t, "card-3's code.start", aguiDir, func(e engineEvent) bool {
			return e.Event == "code.start" && strings.Contains(string(e.Params), `"cardId":"card-3"`)
		})
		if err := a.conn.Call(ctx, "onCardStopped", alcove.CardStopped{CardID: "card-3", Bot: "gxqt-dev", Reason: "主人取消了卡片"}, nil); err != nil {
			t.Fatal(err)
		}
		find(t, "card-3's code.stop", aguiDir, func(e engineEvent) bool {
			return e.Event == "code.stop" && strings.Contains(string(e.Params), `"cardId":"card-3"`)
		})

		// 5. One more that just runs, for the next start to ask about.
		c.script(ctx, "s5", "task.launch", launchParams("a4", "t4", "i4", "bot:gxqt-dev"))
		answered(t, orgDir, "task.launch", "a4")
		find(t, "card-4's code.start", aguiDir, func(e engineEvent) bool {
			return e.Event == "code.start" && strings.Contains(string(e.Params), `"cardId":"card-4"`)
		})

		time.Sleep(500 * time.Millisecond)
		for card, want := range map[string]int{"card-legacy": 1, "card-1": 1, "card-2": 0, "card-3": 0, "card-4": 0} {
			if n := len(codeCalls(aguiDir, "code.resume", card)); n != want {
				t.Fatalf("%s: %d code.resume, want %d", card, n, want)
			}
		}
		resumedFirst = []string{"card-legacy", "card-1"}
	})
	if t.Failed() {
		return
	}

	t.Run("sidecar starts again", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		a := &mbAlcove{t: t, ctx: ctx, bots: bots}
		stop := a.start()
		defer stop()
		// The card it holds and has not asked about: asked now (the engine
		// leaves a task that runs as it is).
		find(t, "card-4's code.resume", aguiDir, func(e engineEvent) bool {
			return e.Event == "code.resume" && strings.Contains(string(e.Params), `"cardId":"card-4"`)
		})
		time.Sleep(500 * time.Millisecond)
		// Asked once per adoption; the organisation's and the cancelled card never.
		for card, want := range map[string]int{"card-legacy": 1, "card-1": 1, "card-2": 0, "card-3": 0, "card-4": 1} {
			if n := len(codeCalls(aguiDir, "code.resume", card)); n != want {
				t.Fatalf("after the restart, %s: %d code.resume, want %d (asked before: %v)", card, n, want, resumedFirst)
			}
		}
	})
}

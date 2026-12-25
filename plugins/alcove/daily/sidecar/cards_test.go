package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func readHostState(t *testing.T, botDir string) map[string]any {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(botDir, "alcove-daily-host.json"))
	if err != nil {
		t.Fatal(err)
	}
	var st map[string]any
	if err := json.Unmarshal(b, &st); err != nil {
		t.Fatal(err)
	}
	return st
}

// onCardCheck is accepted with {}, becomes one human:false Trigger with the
// review facts, and the same cardId+round is deduplicated before the engine
// even runs.
func TestOnCardCheckQueuesDedupedTrigger(t *testing.T) {
	ctx, a, cleanup := panelSetup(t)
	defer cleanup()
	notice := map[string]any{"bot": "index", "cardId": "c1", "round": 1, "title": "修导航", "body": "窄屏菜单",
		"doneMeans": "菜单能展开", "userWords": "菜单折不起来", "note": "看成品", "deliverable": map[string]any{"kind": "answer", "text": "已修"},
		"checks": []map[string]any{{"verdict": "return", "note": "还不行"}}}
	var out map[string]any
	if err := a.conn.Call(ctx, "onCardCheck", notice, &out); err != nil {
		t.Fatal(err)
	}
	if err := a.conn.Call(ctx, "onCardCheck", notice, &out); err != nil {
		t.Fatal(err)
	}
	st := readHostState(t, a.botDir)
	backlog, _ := st["backlog"].([]any)
	if len(backlog) != 1 {
		t.Fatalf("backlog after duplicate onCardCheck: %d %+v", len(backlog), backlog)
	}
	tr := backlog[0].(map[string]any)
	if tr["human"] != false || tr["id"] != "card-check-c1-1" {
		t.Fatalf("trigger %+v", tr)
	}
	text, _ := tr["text"].(string)
	for _, want := range []string{"标题：修导航", "完成标准：菜单能展开", "用户原话：菜单折不起来", "成果：answer；已修", "还不行"} {
		if !strings.Contains(text, want) {
			t.Fatalf("trigger text missing %q: %s", want, text)
		}
	}
	// The engine receives it after it starts.
	a.input(ctx, "in-1", "你好")
	a.waitFor("trigger delivered", func() bool {
		es := engineState(t, a)
		triggers, _ := es["triggers"].(map[string]any)
		_, ok := triggers["card-check-c1-1"]
		return ok
	})
}

// A new host with cards.adopt gets an Index Ticket as a card, not a task
// panel row; card.check fills by and goes to cards.check for other cards.
func TestCardsAdoptAndCheckWire(t *testing.T) {
	ctx, a, cleanup := panelSetup(t)
	defer cleanup()
	a.mu.Lock()
	a.cardsOn = true
	a.mu.Unlock()
	a.input(ctx, "in-1", "你好")
	a.waitFor("reply", a.shows("收到：你好"))
	a.input(ctx, "in-2", "ticket tkA running")
	a.waitFor("adopt called", func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		return len(a.cardAdopts) == 1
	})
	a.mu.Lock()
	adopt := a.cardAdopts[0]
	a.mu.Unlock()
	if adopt.By != "index" || adopt.Key != "tkA" || adopt.Title != "票 tkA" {
		t.Fatalf("adopt %+v", adopt)
	}
	// A card.check from the engine reaches Alcove with by filled by the sidecar.
	a.input(ctx, "in-3", "check card-other pass 窄屏可用")
	a.waitFor("cards.check", func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		return len(a.cardChecks) == 1
	})
	a.mu.Lock()
	check := a.cardChecks[0]
	a.mu.Unlock()
	if check.ID != "card-other" || check.By != "index" || check.Verdict != "pass" || check.Note != "窄屏可用" {
		t.Fatalf("cards.check %+v", check)
	}
	time.Sleep(50 * time.Millisecond)
	a.mu.Lock()
	_, panel := a.panel["tkA"]
	a.mu.Unlock()
	if panel {
		t.Fatal("adopted Ticket also went to the task panel")
	}
}

// An accepted return reaches the engine as plan.update acceptance-return,
// the engine reopens the same Ticket with a new Assignment, and its next done
// is a second acceptance round. An engine refusal becomes ask for the person.
func TestAdoptedReturnReachesEngineAndRefusalAsks(t *testing.T) {
	ctx, a, cleanup := panelSetup(t)
	defer cleanup()
	a.mu.Lock()
	a.cardsOn = true
	a.mu.Unlock()
	a.input(ctx, "in-1", "你好")
	a.waitFor("reply", a.shows("收到：你好"))

	// First done is reviewed once; the review Trigger is delivered.
	a.input(ctx, "in-2", "ticketrun tk-ret a1")
	a.waitFor("adopted", func() bool {
		st := readHostState(t, a.botDir)
		adopted, _ := st["adoptedCards"].(map[string]any)
		_, ok := adopted["card-tk-ret"]
		return ok
	})
	a.input(ctx, "in-3", "ticketdone tk-ret a1")
	a.waitFor("first acceptance trigger", func() bool {
		triggers, _ := engineState(t, a)["triggers"].(map[string]any)
		_, ok := triggers["card-check-card-tk-ret-1"]
		return ok
	})

	// Index returns it with a concrete defect; host sends acceptance-return
	// and the fake engine reopens the Ticket with a fresh Assignment.
	a.input(ctx, "in-4", "check card-tk-ret return 还差窄屏")
	a.waitFor("plan.update acceptance-return", func() bool {
		es := engineState(t, a)
		ups, _ := es["planUpdates"].([]any)
		for _, u := range ups {
			m, _ := u.(map[string]any)
			ch, _ := m["change"].(map[string]any)
			if m["id"] == "tk-ret" && ch["kind"] == "acceptance-return" && ch["text"] == "还差窄屏" {
				return true
			}
		}
		return false
	})
	a.waitFor("card running after return", func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		for _, u := range a.cardUpdates {
			if u.ID == "card-tk-ret" && u.State == "running" && strings.Contains(u.Note, "还差窄屏") {
				return true
			}
		}
		return false
	})

	// The reworked Ticket finishing again is acceptance round 2.
	a.input(ctx, "in-5", "ticketdone tk-ret a-tk-ret-r1")
	a.waitFor("second acceptance trigger", func() bool {
		triggers, _ := engineState(t, a)["triggers"].(map[string]any)
		_, ok := triggers["card-check-card-tk-ret-2"]
		return ok
	})

	// A Ticket id "no-" is refused by the fake engine: the return must not be
	// lost, it becomes ask for the person with the reason in the question.
	a.input(ctx, "in-6", "ticketrun no-tk a9")
	a.waitFor("no-tk adopted", func() bool {
		st := readHostState(t, a.botDir)
		adopted, _ := st["adoptedCards"].(map[string]any)
		_, ok := adopted["card-no-tk"]
		return ok
	})
	a.input(ctx, "in-7", "ticketdone no-tk a9")
	a.waitFor("no-tk acceptance trigger", func() bool {
		triggers, _ := engineState(t, a)["triggers"].(map[string]any)
		_, ok := triggers["card-check-card-no-tk-1"]
		return ok
	})
	a.input(ctx, "in-8", "check card-no-tk return 再改一下")
	a.waitFor("refused return turned into ask", func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		for _, u := range a.cardUpdates {
			if u.ID == "card-no-tk" && u.State == "waiting" && u.Question != nil &&
				strings.Contains(*u.Question, "退回没有送到执行者") && strings.Contains(*u.Question, "fake engine refuses no-tk") {
				return true
			}
		}
		return false
	})
}

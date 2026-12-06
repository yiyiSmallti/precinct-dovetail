package host

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"
)

// [N19 8a0a246 2ace95d] What the engine changes through the host (schedule.set,
// schedule.cancel, a card in channel.send) and a click on a card are
// acknowledged only once stored: when the state file cannot be written the
// call fails and nothing changed in memory either, so the engine's retry or
// the person's next click finds the state as it was. A stored, unanswered
// card stays answerable however old it is.
func TestProp_EngineChangesAckedOnlyOnceStored(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) { engineChangesModel(t, false) })
}

// NB1 (found by the property above, fixed): a click on an unanswered card
// older than keep, when the state file could not be written, lost the card.
// save pruned in memory before it wrote, and the card was answered by then,
// so it was dropped; Action's rollback only reset the detached card. save now
// puts back what it dropped when the write fails.
func TestProp_FailedClickKeepsOldCardAnswerable(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) { engineChangesModel(t, true) })
}

// engineChangesModel runs the model; failedOldClicks lets a click on a card
// older than keep meet a failing disk (NB1 above).
func engineChangesModel(t *rapid.T, failedOldClicks bool) {
	{
		h := newPropHost(t)
		defer h.Close()
		s := &session{h: h, attached: true}
		ctx := context.Background()
		blocker := filepath.Join(h.cfg.BotDir, StateFile+".tmp")
		base := time.Now().UTC().Add(48 * time.Hour)

		schedules := map[string]string{} // id → at
		cards := map[string]string{}     // id → answered ("" unanswered)
		oldCards := map[string]bool{}    // cards dated before keep
		check := func(where string) {
			h.mu.Lock()
			gotS := map[string]string{}
			for id, sc := range h.st.Schedules {
				gotS[id] = sc.At
			}
			gotC := map[string]string{}
			for id, c := range h.st.Cards {
				gotC[id] = c.Answered
			}
			h.mu.Unlock()
			if fmt.Sprint(gotS) != fmt.Sprint(schedules) || fmt.Sprint(gotC) != fmt.Sprint(cards) {
				t.Fatalf("%s: schedules %v cards %v, want %v %v", where, gotS, gotC, schedules, cards)
			}
		}
		stored := func() {
			st, err := loadState(h.cfg.BotDir)
			if err != nil {
				t.Fatal(err)
			}
			gotS := map[string]string{}
			for id, sc := range st.Schedules {
				gotS[id] = sc.At
			}
			gotC := map[string]string{}
			for id, c := range st.Cards {
				gotC[id] = c.Answered
			}
			if fmt.Sprint(gotS) != fmt.Sprint(schedules) || fmt.Sprint(gotC) != fmt.Sprint(cards) {
				t.Fatalf("stored schedules %v cards %v, acknowledged %v %v", gotS, gotC, schedules, cards)
			}
		}

		for i, steps := 0, rapid.IntRange(1, 15).Draw(t, "steps"); i < steps; i++ {
			fails := rapid.IntRange(0, 2).Draw(t, "diskFails") == 0
			op := rapid.IntRange(0, 3).Draw(t, "op")
			id := fmt.Sprintf("x%d", rapid.IntRange(0, 2).Draw(t, "id"))
			var at string
			var old bool
			switch op {
			case 0:
				at = base.Add(time.Duration(rapid.IntRange(0, 5).Draw(t, "hour")) * time.Hour).Format(time.RFC3339Nano)
			case 2:
				old = rapid.Bool().Draw(t, "oldCard")
			case 3:
				if oldCards[id] && cards[id] == "" && !failedOldClicks {
					fails = false
				}
			}
			if fails {
				os.Mkdir(blocker, 0o700)
			}
			var err error
			var wantErr bool
			switch op {
			case 0:
				raw, _ := json.Marshal(map[string]any{"schedule": Schedule{ID: id, At: at, Timezone: "UTC", Action: ScheduleAction{}}})
				_, err = s.Request(ctx, "schedule.set", raw)
				wantErr = fails
				if !fails {
					schedules[id] = at
				}
			case 1:
				raw, _ := json.Marshal(map[string]string{"id": id})
				_, err = s.Request(ctx, "schedule.cancel", raw)
				wantErr = fails
				if !fails {
					delete(schedules, id)
				}
			case 2:
				when := time.Now().UTC()
				if old {
					when = when.Add(-2 * keep)
				}
				m := OutboxMessage{ID: id, Text: "ok?", Kind: "message", TicketID: "tk-" + id, At: when.Format(time.RFC3339Nano),
					Channel: json.RawMessage(`{"source":"chat"}`), Actions: []MessageAction{{ID: "yes", Kind: "reply", Label: "好"}}}
				raw, _ := json.Marshal(map[string]any{"message": m})
				_, err = s.Request(ctx, "channel.send", raw)
				_, had := cards[id]
				wantErr = fails && !had
				if !wantErr && !had {
					cards[id] = ""
					oldCards[id] = old
				}
			case 3:
				err = h.Action(id, "yes")
				ans, had := cards[id]
				wantErr = !had || (fails && ans == "")
				if had && ans == "" && !fails {
					cards[id] = "yes"
					if oldCards[id] {
						// Answered and older than keep: pruned by this save.
						delete(cards, id)
					}
				}
			}
			os.Remove(blocker)
			if (err != nil) != wantErr {
				t.Fatalf("op %d on %s (disk fails %v): err %v, want error %v", op, id, fails, err, wantErr)
			}
			check(fmt.Sprintf("after op %d on %s", op, id))
		}
		if len(schedules)+len(cards) > 0 {
			stored()
		}
	}
}

// [N18 33c9a4d] [N19 8a0a246 2ace95d] Saving prunes only what nothing can
// still need: an unanswered card or reminder stays however old (its buttons
// are live), and a fired occurrence the engine has not acknowledged keeps its
// ledger entry (the engine's next schedule.sync must not re-arm it).
func TestProp_SaveKeepsWhatIsStillLive(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		dir, err := os.MkdirTemp("", "stateprop")
		if err != nil {
			t.Fatal(err)
		}
		defer os.RemoveAll(dir)
		now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
		s := newState()
		var wantCards, wantRem, wantLedger []string
		for i, n := 0, rapid.IntRange(0, 6).Draw(t, "cards"); i < n; i++ {
			id := fmt.Sprintf("c%d", i)
			old, answered := rapid.Bool().Draw(t, "cardOld"), rapid.Bool().Draw(t, "cardAnswered")
			c := &card{Text: "t", Actions: []MessageAction{{ID: "a", Kind: "reply", Label: "a"}}, At: now.Add(-time.Hour)}
			if old {
				c.At = now.Add(-keep - time.Hour)
			}
			if answered {
				c.Answered = "a"
			}
			s.Cards[id] = c
			if !old || !answered {
				wantCards = append(wantCards, id)
			}
		}
		for i, n := 0, rapid.IntRange(0, 6).Draw(t, "reminders"); i < n; i++ {
			id := fmt.Sprintf("r%d", i)
			old, answered := rapid.Bool().Draw(t, "remOld"), rapid.Bool().Draw(t, "remAnswered")
			r := &reminder{Text: "t", At: now.Add(-time.Hour)}
			if old {
				r.At = now.Add(-keep - time.Hour)
			}
			if answered {
				r.Answered = "done"
			}
			s.Reminders[id] = r
			if !old || !answered {
				wantRem = append(wantRem, id)
			}
		}
		for i, n := 0, rapid.IntRange(0, 6).Draw(t, "ledger"); i < n; i++ {
			at := now.Add(-time.Duration(i+1) * time.Hour)
			old, pending := rapid.Bool().Draw(t, "ledgerOld"), rapid.Bool().Draw(t, "pending")
			fired := now.Add(-time.Hour)
			if old {
				fired = now.Add(-keep - time.Hour)
			}
			id := fmt.Sprintf("s%d", i)
			k := occurrence(id, at)
			s.Ledger[k] = fired
			if pending {
				s.Fired = append(s.Fired, Fired{ID: id, At: at.Format(time.RFC3339Nano)})
			}
			if !old || pending {
				wantLedger = append(wantLedger, k)
			}
		}
		if err := s.save(dir, now); err != nil {
			t.Fatal(err)
		}
		got, err := loadState(dir)
		if err != nil {
			t.Fatal(err)
		}
		keys := func(m any) string {
			var ks []string
			switch m := m.(type) {
			case map[string]*card:
				for k := range m {
					ks = append(ks, k)
				}
			case map[string]*reminder:
				for k := range m {
					ks = append(ks, k)
				}
			case map[string]time.Time:
				for k := range m {
					ks = append(ks, k)
				}
			}
			sort.Strings(ks)
			return strings.Join(ks, ",")
		}
		srt := func(v []string) string { sort.Strings(v); return strings.Join(v, ",") }
		if g, w := keys(got.Cards), srt(wantCards); g != w {
			t.Fatalf("cards kept %q, want %q", g, w)
		}
		if g, w := keys(got.Reminders), srt(wantRem); g != w {
			t.Fatalf("reminders kept %q, want %q", g, w)
		}
		if g, w := keys(got.Ledger), srt(wantLedger); g != w {
			t.Fatalf("ledger kept %q, want %q", g, w)
		}
	})
}

// [N18 33c9a4d] [NB1] A click on a reminder card is stored before it is
// acknowledged: a failed save leaves the card unanswered and answerable, a
// stored answer sticks. failedOld lets the save fail on a reminder older than
// keep, which loses it (NB1, as for cards).
func reminderAnswersModel(t *rapid.T, failedOld bool) {
	h := newPropHost(t)
	defer h.Close()
	blocker := filepath.Join(h.cfg.BotDir, StateFile+".tmp")
	n := rapid.IntRange(1, 4).Draw(t, "reminders")
	old := map[string]bool{}
	answered := map[string]bool{}
	gone := map[string]bool{}
	var olds []bool
	for i := 0; i < n; i++ {
		olds = append(olds, rapid.Bool().Draw(t, "old"))
	}
	h.mu.Lock()
	for i, o := range olds {
		id := fmt.Sprintf("r%d", i)
		at := time.Now().Add(-time.Hour)
		if o {
			at = time.Now().Add(-2 * keep)
		}
		h.st.Reminders[id] = &reminder{Text: "喝水", At: at}
		old[id] = o
	}
	h.mu.Unlock()
	for i, steps := 0, rapid.IntRange(1, 10).Draw(t, "steps"); i < steps; i++ {
		id := fmt.Sprintf("r%d", rapid.IntRange(0, n-1).Draw(t, "id"))
		action := rapid.SampledFrom([]string{"done", "snooze:10m", "snooze:1h", "snooze:tomorrow"}).Draw(t, "action")
		fails := rapid.IntRange(0, 2).Draw(t, "diskFails") == 0
		if old[id] && !answered[id] && !failedOld {
			fails = false
		}
		if fails {
			os.Mkdir(blocker, 0o700)
		}
		err := h.Action(id, action)
		os.Remove(blocker)
		switch {
		case gone[id]:
			// Answered and older than keep: pruned, nothing left to click.
		case answered[id] && err != nil:
			t.Fatalf("click on answered reminder %s: %v", id, err)
		case !answered[id] && fails && err == nil:
			t.Fatalf("click on %s acknowledged although not stored", id)
		case !answered[id] && !fails && err != nil:
			t.Fatalf("click on %s refused with a working disk: %v", id, err)
		}
		if err == nil && !answered[id] {
			answered[id] = true
			gone[id] = old[id]
		}
		h.mu.Lock()
		for rid := range old {
			r := h.st.Reminders[rid]
			switch {
			case gone[rid]:
			case r == nil:
				h.mu.Unlock()
				t.Fatalf("reminder %s lost from memory (answered %v, old %v)", rid, answered[rid], old[rid])
			case (r.Answered != "") != answered[rid]:
				h.mu.Unlock()
				t.Fatalf("reminder %s answered=%q, want answered %v", rid, r.Answered, answered[rid])
			}
		}
		h.mu.Unlock()
	}
}

func TestProp_ReminderAnswersAckedOnlyOnceStored(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) { reminderAnswersModel(t, false) })
}

// NB1 for reminder cards (fixed): answerReminderLocked rolls back like
// Action does for cards; a failed state.save puts back what it pruned, so
// the old reminder stays answerable.
func TestProp_FailedReminderAnswerKeepsOldCard(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) { reminderAnswersModel(t, true) })
}

// TestFailedSaveKeepsWhatItWouldPrune: when the state file cannot be
// written, save puts back the expired entries it dropped, so an answer whose
// save failed (and is rolled back) leaves an old card or reminder where it
// was (NB1; answerReminderLocked rolls back like Action does).
func TestFailedSaveKeepsWhatItWouldPrune(t *testing.T) {
	dir := t.TempDir()
	now := time.Now().UTC()
	old := now.Add(-keep - time.Hour)
	st := &state{
		Ledger:    map[string]time.Time{"l@x": old},
		Inputs:    map[string]time.Time{"in": old},
		Cards:     map[string]*card{"c": {Answered: "ok", At: old}},
		Reminders: map[string]*reminder{"r": {Answered: "✅ 已完成", At: old}},
		Tasks:     map[string]*localTask{},
	}
	if err := os.Mkdir(filepath.Join(dir, StateFile+".tmp"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := st.save(dir, now); err == nil {
		t.Fatal("save into a blocked temp file succeeded")
	}
	if st.Cards["c"] == nil || st.Reminders["r"] == nil || len(st.Ledger) != 1 || len(st.Inputs) != 1 {
		t.Fatalf("failed save dropped entries: cards %v reminders %v ledger %v inputs %v", st.Cards, st.Reminders, st.Ledger, st.Inputs)
	}
	os.Remove(filepath.Join(dir, StateFile+".tmp"))
	if err := st.save(dir, now); err != nil {
		t.Fatal(err)
	}
	if len(st.Cards)+len(st.Reminders)+len(st.Ledger)+len(st.Inputs) != 0 {
		t.Fatalf("expired entries kept after a successful save")
	}
}

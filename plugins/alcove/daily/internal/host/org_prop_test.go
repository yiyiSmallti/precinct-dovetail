package host

// Property tests generalising fixed bugs; see docs/property-tests.md (fix ids in brackets).

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"testing"
	"time"

	"pgregory.net/rapid"
)

// [N17 28640fd, org.fired] Occurrences the cloud reports while the disk
// sometimes fails: every report the host acknowledged is on disk (its ledger
// entry, the schedule it took away, the Fired the engine is to hear of), so a
// retry after a refused report is taken again instead of answered from memory.
func TestProp_OrgFiredAckedOnlyOnceStored(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		h := newPropHost(t)
		defer h.Close()
		blocker := filepath.Join(h.cfg.BotDir, StateFile+".tmp")
		base := time.Now().Add(-time.Hour).UTC().Truncate(time.Second)
		n := rapid.IntRange(1, 3).Draw(t, "schedules")
		h.mu.Lock()
		for i := 0; i < n; i++ {
			id := fmt.Sprintf("s%d", i)
			h.st.Schedules[id] = Schedule{ID: id, At: base.Add(time.Duration(i) * time.Minute).Format(time.RFC3339Nano), Timezone: "UTC",
				Action: ScheduleAction{Kind: "notify", Text: "x"}, CreatedBy: json.RawMessage(`{"source":"engine","id":"prop"}`)}
		}
		if err := h.saveLocked(); err != nil {
			h.mu.Unlock()
			t.Fatal(err)
		}
		h.mu.Unlock()
		snapshot := func(st *state) (ledger, schedules []string, fired int) {
			for k := range st.Ledger {
				ledger = append(ledger, k)
			}
			for k := range st.Schedules {
				schedules = append(schedules, k)
			}
			sort.Strings(ledger)
			sort.Strings(schedules)
			return ledger, schedules, len(st.Fired)
		}
		for step, steps := 0, rapid.IntRange(1, 8).Draw(t, "reports"); step < steps; step++ {
			i := rapid.IntRange(0, n-1).Draw(t, "id")
			id := fmt.Sprintf("s%d", i)
			at := base.Add(time.Duration(i) * time.Minute)
			if rapid.Bool().Draw(t, "otherOccurrence") {
				at = at.Add(24 * time.Hour)
			}
			stamp := at.Format(time.RFC3339Nano)
			for attempt := 0; ; attempt++ {
				fails := attempt < 2 && rapid.IntRange(0, 2).Draw(t, "diskFails") == 0
				if fails {
					os.Mkdir(blocker, 0o700)
				}
				h.mu.Lock()
				_, seen := h.st.Ledger[occurrence(id, at)]
				h.mu.Unlock()
				_, err := h.orgFired(id, stamp, at)
				os.Remove(blocker)
				if fails && err == nil && !seen {
					t.Fatalf("report %s acknowledged although not stored", stamp)
				}
				if err != nil {
					if !fails || seen {
						t.Fatalf("report %s refused with a working disk: %v", stamp, err)
					}
					continue
				}
				break
			}
			disk, err := loadState(h.cfg.BotDir)
			if err != nil {
				t.Fatal(err)
			}
			h.mu.Lock()
			ml, ms, mf := snapshot(h.st)
			h.mu.Unlock()
			dl, ds, df := snapshot(disk)
			if fmt.Sprint(ml, ms, mf) != fmt.Sprint(dl, ds, df) {
				t.Fatalf("after %s@%s: memory %v %v %d, disk %v %v %d", id, stamp, ml, ms, mf, dl, ds, df)
			}
		}
	})
}

// [N16 db4165a] A card's answer goes back where its ticket lives: clicked in
// the app, a card from a Feishu conversation answers on that conversation's
// thread and channel, and any other card on the main chat.
func TestProp_CardAnswerKeepsItsThread(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		h := newPropHost(t)
		defer h.Close()
		n := rapid.IntRange(1, 4).Draw(t, "cards")
		threads := make([]string, n)
		for i := range threads {
			if rapid.Bool().Draw(t, "fromFeishu") {
				threads[i] = rapid.SampledFrom([]string{"oc_a", "oc_a:om_1", "oc_b"}).Draw(t, "thread")
			}
		}
		// Draw nothing while holding h.mu: a Draw can end the run, and Close needs the lock.
		h.mu.Lock()
		for i := range threads {
			id := fmt.Sprintf("m%d", i)
			c := &card{TicketID: "tk-" + id, Text: "合并吗？", Actions: []MessageAction{{ID: "ok", Kind: "confirm", Label: "确认"}, {ID: "no", Kind: "reject", Label: "不了"}}, At: time.Now()}
			if threads[i] != "" {
				c.Channel, _ = json.Marshal(ChannelRef{Source: larkSource, Thread: threads[i], Address: map[string]string{"chatId": "oc_chat"}})
			}
			h.st.Cards[id] = c
		}
		h.mu.Unlock()
		for _, i := range rapid.SliceOfNDistinct(rapid.IntRange(0, n-1), 1, n, rapid.ID[int]).Draw(t, "clicks") {
			id := fmt.Sprintf("m%d", i)
			if err := h.Action(id, rapid.SampledFrom([]string{"ok", "no"}).Draw(t, "action")); err != nil {
				t.Fatalf("click %s: %v", id, err)
			}
			h.mu.Lock()
			var got *Trigger
			for k := range h.st.Backlog {
				if tr := h.st.Backlog[k]; len(tr.ID) > len("action-"+id) && tr.ID[:len("action-"+id)+1] == "action-"+id+"-" {
					got = &tr
				}
			}
			h.mu.Unlock()
			if got == nil {
				t.Fatalf("click on %s queued no Trigger", id)
			}
			wantThread, wantSource := ThreadRef{Source: "chat", ID: "main"}, "chat"
			if threads[i] != "" {
				wantThread, wantSource = ThreadRef{Source: larkSource, ID: threads[i]}, larkSource
			}
			var ch ChannelRef
			raw, _ := json.Marshal(got.Channel)
			json.Unmarshal(raw, &ch)
			if len(got.Threads) != 1 || got.Threads[0] != wantThread || ch.Source != wantSource || (threads[i] != "" && ch.Thread != threads[i]) {
				t.Fatalf("answer to %s (thread %q) on %+v channel %s", id, threads[i], got.Threads, raw)
			}
		}
	})
}

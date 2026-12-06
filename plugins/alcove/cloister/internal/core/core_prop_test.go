package core

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	alcove "github.com/yiyiSmallti/precinct-dovetail/sdk/alcove-plugin-go"
	"pgregory.net/rapid"
)

// Property tests generalising fixed bugs; see docs/property-tests.md for the
// inventory (fix ids in brackets).

// localCardAction draws one button id a local task card can carry
// (localtasks.go): run:<ws>, cloud:<ws>, decline, stop.
func localCardAction() *rapid.Generator[string] {
	ws := rapid.StringMatching(`[a-z0-9]{1,26}`)
	return rapid.OneOf(
		rapid.Map(ws, func(w string) string { return "run:" + w }),
		rapid.Map(ws, func(w string) string { return "cloud:" + w }),
		rapid.SampledFrom([]string{"decline", "stop"}),
	)
}

// [B12] Every button a local task card puts on Alcove's task panel has an
// id Alcove accepts ([a-z0-9_-]{1,32}), and a click on it comes back as the
// card's own action id.
func TestProp_PanelActionIDsValidAndRoundTrip(t *testing.T) {
	h := newFakeHost()
	h.tasks = map[string]alcove.PanelTask{}
	dir := t.TempDir()
	c, err := New(Config{DataDir: filepath.Join(dir, "c"), LinkFile: filepath.Join(dir, "l.json"), Panel: true}, h)
	if err != nil {
		t.Fatal(err)
	}
	c.Close()
	valid := regexp.MustCompile(`^[a-z0-9_-]{1,32}$`)
	rapid.Check(t, func(t *rapid.T) {
		ids := rapid.SliceOfNDistinct(localCardAction(), 1, 4, func(s string) string { return s }).Draw(t, "actions")
		var actions []alcove.CardAction
		for _, id := range ids {
			actions = append(actions, alcove.CardAction{ID: id, Label: "x"})
		}
		lt := &LocalTask{ID: "asg_" + rapid.StringMatching(`[a-z0-9]{1,8}`).Draw(t, "task"), Title: "t", State: "offered"}
		c.upsertLocalPanel(context.Background(), lt, "body", actions, "")
		h.mu.Lock()
		row, ok := h.tasks[localPanelID(lt.ID)]
		h.mu.Unlock()
		if !ok || len(row.Actions) != len(ids) {
			t.Fatalf("panel row for %v: %+v", ids, row)
		}
		for i, a := range row.Actions {
			if !valid.MatchString(a.ID) {
				t.Fatalf("card action %q is %q on the panel, which Alcove refuses", ids[i], a.ID)
			}
			if back := cardActionID(a.ID); back != ids[i] {
				t.Fatalf("card action %q -> panel %q -> %q", ids[i], a.ID, back)
			}
		}
	})
}

// noticeModel is the queue the daily assistant should eventually get: the
// latest item per id, in the order of their last post, at most maxNotices
// items with the oldest ordinary item dropped first (never a clear); a wipe
// keeps only earlier wipe notices, then queues a clear and its own notice.
type noticeModel struct{ q []Notice }

func (m *noticeModel) post(item alcove.InboxItem) {
	var q []Notice
	for _, n := range m.q {
		if n.Clear || n.Item.ID != item.ID {
			q = append(q, n)
		}
	}
	q = append(q, Notice{Item: item})
	for over := len(q) - maxNotices; over > 0; over-- {
		for i, n := range q {
			if !n.Clear {
				q = append(q[:i:i], q[i+1:]...)
				break
			}
		}
	}
	m.q = q
}

func (m *noticeModel) wipe() {
	var q []Notice
	for _, n := range m.q {
		if !n.Clear && strings.HasPrefix(n.Item.ID, wipePrefix) {
			q = append(q, n)
		}
	}
	m.q = append(q, Notice{Clear: true}, Notice{Item: alcove.InboxItem{ID: wipePrefix + "?", Text: "wipe"}})
}

func noticeKey(n Notice) string {
	if n.Clear {
		return "<clear>"
	}
	if strings.HasPrefix(n.Item.ID, wipePrefix) && n.Item.Text == "wipe" {
		return "<wipe notice>"
	}
	return n.Item.ID + "=" + n.Item.Text
}

// [B13 B14 B15] Whatever mix of posts and wipes happens while daily is not
// connected: the queue holds one entry per item id (the latest), at most
// maxNotices of them, never loses a clear to the cap, and a wipe drops
// every queued org item except earlier wipe notices.
func TestProp_NoticeQueueMatchesModel(t *testing.T) {
	h := newFakeHost()
	dir := t.TempDir()
	// Not started, then closed: no org link, and the flush post() and wipe()
	// spawn does not run, so the queue is what daily would get on connect.
	c, err := New(Config{DataDir: filepath.Join(dir, "c"), LinkFile: filepath.Join(dir, "l.json")}, h)
	if err != nil {
		t.Fatal(err)
	}
	c.Close()
	rapid.Check(t, func(t *rapid.T) {
		c.mu.Lock()
		c.st = State{}
		c.mu.Unlock()
		m := &noticeModel{}
		// Few ids exercise replacement; many exercise the cap.
		steps, overCap := rapid.IntRange(1, 40).Draw(t, "steps"), rapid.IntRange(0, 4).Draw(t, "overCap") == 0
		if overCap {
			// A queue close to the cap, as daily being away for long leaves
			// it: ordinary items, earlier wipe notices and clears anywhere.
			steps = rapid.IntRange(1, 12).Draw(t, "steps")
			n := rapid.IntRange(maxNotices-8, maxNotices).Draw(t, "queued")
			var pre []Notice
			for i := 0; i < n; i++ {
				nt := Notice{Seq: int64(i + 1), Item: alcove.InboxItem{ID: fmt.Sprintf("q%d", i), Kind: "message", Text: "q"}}
				kind := rapid.IntRange(0, 15).Draw(t, "kind")
				if i == 0 && rapid.Bool().Draw(t, "clearAtHead") {
					kind = 0
				}
				switch kind {
				case 0:
					nt = Notice{Seq: int64(i + 1), Clear: true}
				case 1:
					nt.Item.ID = fmt.Sprintf("%sq%d", wipePrefix, i)
				}
				pre = append(pre, nt)
			}
			// No draws while holding mu: a draw may abort the run.
			c.mu.Lock()
			c.st.Notices, c.st.NoticeSeq = append([]Notice(nil), pre...), int64(n)
			m.q = pre
			c.mu.Unlock()
		}
		for i := 0; i < steps; i++ {
			if !overCap && rapid.IntRange(0, 8).Draw(t, "op") == 0 {
				c.mu.Lock()
				c.st.DeviceState = "active"
				c.mu.Unlock()
				c.wipe("wipe")
				m.wipe()
				continue
			}
			id := fmt.Sprintf("n%d", rapid.IntRange(0, 2).Draw(t, "id"))
			if overCap && rapid.Bool().Draw(t, "newID") {
				id = fmt.Sprintf("u%d", i) // grows the queue
			}
			if rapid.IntRange(0, 9).Draw(t, "wipeItem") == 0 {
				id = wipePrefix + id
			}
			item := alcove.InboxItem{ID: id, Kind: "message", Text: fmt.Sprint(i)}
			c.post(item)
			m.post(item)
		}
		c.mu.Lock()
		got := append([]Notice(nil), c.st.Notices...)
		c.mu.Unlock()
		if len(got) != len(m.q) {
			t.Fatalf("queue has %d notices, model %d", len(got), len(m.q))
		}
		seen := map[string]bool{}
		for i := range got {
			if g, w := noticeKey(got[i]), noticeKey(m.q[i]); g != w {
				t.Fatalf("notice %d is %s, want %s", i, g, w)
			}
			if !got[i].Clear {
				if seen[got[i].Item.ID] {
					t.Fatalf("two queued notices for %s", got[i].Item.ID)
				}
				seen[got[i].Item.ID] = true
			}
			if i > 0 && got[i].Seq <= got[i-1].Seq {
				t.Fatalf("notice seqs out of order at %d: %d after %d", i, got[i].Seq, got[i-1].Seq)
			}
		}
	})
}

// [B16] However daily's org.turn_done for each trigger interleaves with
// its org.deliver answer (before pump has counted the delivery or after),
// a turn whose triggers were all delivered and answered is closed in
// Cloister promptly, not left for the turn timeout.
func TestProp_TurnClosesWhateverDoneTiming(t *testing.T) {
	c, fc, h, d := setup(t, Config{})
	fc.with(func() { fc.approved = true })
	join(t, c, fc, h)
	eventually(t, "stream connected", func() bool { return strings.Contains(c.Status(), "已连接") })
	botRunsOn(t, fc, "device")
	n := 0
	rapid.Check(t, func(t *rapid.T) {
		n++
		turn := fmt.Sprintf("turn_p%d", n)
		size := rapid.IntRange(1, 3).Draw(t, "triggers")
		// early[i]: daily reports done for trigger i before its org.deliver
		// answer reaches pump.
		early := rapid.SliceOfN(rapid.Bool(), size, size).Draw(t, "doneBeforeDeliverAnswer")
		holds := make([]chan struct{}, size+1)
		for i := range holds {
			holds[i] = make(chan struct{})
		}
		var trigs []any
		idx := map[string]int{}
		for i := 0; i < size; i++ {
			id := fmt.Sprintf("trg_p%d_%d", n, i)
			idx[id] = i
			trigs = append(trigs, map[string]any{"id": id, "source": "client", "threads": []any{map[string]any{"source": "client", "id": "main"}},
				"actor": map[string]any{"source": "client", "id": "u1"}, "human": true, "at": "2026-11-01T00:00:00Z", "text": "早", "meta": map[string]any{}})
		}
		// Every trigger is delivered once and answered by its own goroutine;
		// the check waits for all of them, so a late answer never reaches the
		// fake engine's connection after the test has closed it.
		var replies sync.WaitGroup
		replies.Add(size)
		d.mu.Lock()
		d.holdDeliver = holds[0]
		d.reply = func(d *fakeDaily, trig map[string]any, tid string) {
			defer replies.Done()
			i := idx[fmt.Sprint(trig["id"])]
			release := func() {
				// The next delivery waits on the next hold.
				d.mu.Lock()
				d.holdDeliver = holds[i+1]
				d.mu.Unlock()
				close(holds[i])
			}
			if early[i] {
				answer(d, trig, tid)
				release()
			} else {
				release()
				time.Sleep(time.Millisecond)
				answer(d, trig, tid)
			}
		}
		d.mu.Unlock()
		fc.push(map[string]any{"type": "bot.turn", "id": "ev_" + turn, "at": "2026-11-01T00:00:00Z", "turn": map[string]any{"turn_id": turn, "triggers": trigs}})
		closed := func() bool {
			var ok bool
			fc.with(func() {
				for _, o := range fc.outbox {
					if o["turn_id"] == turn {
						ok = true
					}
				}
			})
			return ok
		}
		for end := time.Now().Add(2 * time.Second); !closed(); time.Sleep(5 * time.Millisecond) {
			if time.Now().After(end) {
				c.mu.Lock()
				tr := c.st.Turns[turn]
				var st string
				if tr != nil {
					st = fmt.Sprintf("delivered %d of %d, done %v", tr.Delivered, len(tr.Triggers), tr.Done)
				}
				c.mu.Unlock()
				t.Fatalf("turn with done-before-answer %v not closed after 2s (%s)", early, st)
			}
		}
		answered := make(chan struct{})
		go func() { replies.Wait(); close(answered) }()
		select {
		case <-answered:
		case <-time.After(2 * time.Second):
			t.Fatalf("not every trigger of the turn was answered after 2s")
		}
		d.mu.Lock()
		d.holdDeliver, d.reply = nil, nil
		d.mu.Unlock()
	})
}

// [B17] Settings page refreshes from several goroutines, each after its own
// state change, whatever the delay each update takes on its way to the
// host: the host is left with the page of the latest state.
func TestProp_SettingsPageEndsAtLatestState(t *testing.T) {
	h := newFakeHost()
	dir := t.TempDir()
	c, err := New(Config{DataDir: filepath.Join(dir, "c"), LinkFile: filepath.Join(dir, "l.json")}, h)
	if err != nil {
		t.Fatal(err)
	}
	c.Close()
	run := 0
	rapid.Check(t, func(t *rapid.T) {
		run++
		k := rapid.IntRange(2, 5).Draw(t, "refreshers")
		delays := rapid.SliceOfN(rapid.IntRange(0, 3), k, k).Draw(t, "delayMs")
		var calls atomic.Int32
		h.mu.Lock()
		h.onUIUpdate = func() {
			if i := int(calls.Add(1)) - 1; i < len(delays) {
				time.Sleep(time.Duration(delays[i]) * time.Millisecond)
			}
		}
		h.mu.Unlock()
		var wg sync.WaitGroup
		for i := 0; i < k; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				c.mu.Lock()
				c.st.DeviceName = fmt.Sprintf("dev-%d-%d", run, i)
				c.mu.Unlock()
				c.refreshUI()
			}(i)
		}
		wg.Wait()
		h.mu.Lock()
		h.onUIUpdate = nil
		got, _ := json.Marshal(h.page)
		h.mu.Unlock()
		want, _ := json.Marshal(c.Page())
		var g, w any
		json.Unmarshal(got, &g)
		json.Unmarshal(want, &w)
		gb, _ := json.Marshal(g)
		wb, _ := json.Marshal(w)
		if !bytes.Equal(gb, wb) {
			c.mu.Lock()
			name := c.st.DeviceName
			c.mu.Unlock()
			t.Fatalf("host page is not the latest (device name now %s, page delays %v):\n%.400s", name, delays, gb)
		}
	})
}

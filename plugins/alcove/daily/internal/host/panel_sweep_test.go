package host

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"slices"
	"sync"
	"testing"
	"time"
)

// panelFake is Alcove's panel as the sidecar sees it: tasks.upsert refuses a
// child whose parent is not shown and a new row past the plugin's limit;
// tasks.remove takes a row's children with it.
type panelFake struct {
	mu       sync.Mutex
	rows     map[string]PanelTask
	limit    int
	onRemove func(id string)   // runs before a remove lands
	onUpsert func(t PanelTask) // runs after an upsert lands
}

func (p *panelFake) upsert(_ context.Context, t PanelTask) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if t.ParentID != "" {
		if _, ok := p.rows[t.ParentID]; !ok {
			return errors.New("parent not pushed")
		}
	}
	if _, ok := p.rows[t.ID]; !ok && len(p.rows) >= p.limit {
		return errors.New("row limit")
	}
	p.rows[t.ID] = t
	if f := p.onUpsert; f != nil {
		p.mu.Unlock()
		f(t)
		p.mu.Lock()
	}
	return nil
}

func (p *panelFake) remove(_ context.Context, id string) error {
	if p.onRemove != nil {
		p.onRemove(id)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.removeLocked(id)
	return nil
}

func (p *panelFake) removeLocked(id string) {
	delete(p.rows, id)
	for cid, c := range p.rows {
		if c.ParentID == id {
			p.removeLocked(cid)
		}
	}
}

func (p *panelFake) ids() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []string
	for id := range p.rows {
		out = append(out, id)
	}
	slices.Sort(out)
	return out
}

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *fakeClock) add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func newPanelHost(t *testing.T, limit int) (*Host, *panelFake, *fakeClock) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := &panelFake{rows: map[string]PanelTask{}, limit: limit}
	clk := &fakeClock{t: time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)}
	h, err := New(Config{BotDir: t.TempDir(), Listener: ln, Endpoint: ln.Addr().String(),
		Launch:          func(context.Context, map[string]string) error { return errors.New("no engine in this test") },
		Post:            func(context.Context, Item) error { return nil },
		UpsertPanelTask: p.upsert, RemovePanelTask: p.remove, Now: clk.now})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h.Close)
	return h, p, clk
}

func ticket(h *Host, id, state, parent string) {
	raw, _ := json.Marshal(map[string]any{"ticket": TicketChanged{ID: id, State: state, Parent: parent, Title: id}})
	h.ticketChanged(raw)
}

// sweep runs the host's timer step and waits for the removals it started.
func sweep(t *testing.T, h *Host) {
	t.Helper()
	h.step()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		h.mu.Lock()
		busy := h.sweeping
		h.mu.Unlock()
		if !busy {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("sweep did not finish")
		}
	}
}

func want(t *testing.T, p *panelFake, ids ...string) {
	t.Helper()
	if got := p.ids(); !slices.Equal(got, ids) {
		t.Fatalf("panel rows = %v, want %v", got, ids)
	}
}

// A finished row leaves the panel once panelKeep has passed, and is kept
// by the host marked deleted; a live row stays however old.
func TestPanelSweepDeletesFinishedRowsLogically(t *testing.T) {
	h, p, clk := newPanelHost(t, 500)
	ticket(h, "a", "done", "")
	ticket(h, "b", "running", "")
	clk.add(panelKeep - time.Minute)
	sweep(t, h)
	want(t, p, "a", "b")

	clk.add(time.Minute)
	sweep(t, h)
	want(t, p, "b")
	h.mu.Lock()
	rec := h.panelRows["a"]
	h.mu.Unlock()
	if rec == nil || rec.deleted.IsZero() || rec.row.State != "done" {
		t.Fatalf("swept row not kept as deleted: %+v", rec)
	}

	// The same finished ticket reported again stays off the panel.
	ticket(h, "a", "done", "")
	want(t, p, "b")
}

// Rows swept off the panel no longer count toward Alcove's row limit.
func TestPanelSweepFreesTheRowLimit(t *testing.T) {
	h, p, clk := newPanelHost(t, 3)
	for _, id := range []string{"a", "b", "c"} {
		ticket(h, id, "done", "")
	}
	ticket(h, "d", "running", "")
	want(t, p, "a", "b", "c") // the limit refused d

	clk.add(panelKeep)
	sweep(t, h)
	ticket(h, "d", "running", "")
	want(t, p, "d")
}

// A parent stays while a child is live or not yet due, since Alcove would
// remove the child with it; once all are due they go together.
func TestPanelSweepKeepsParentOfHeldChild(t *testing.T) {
	h, p, clk := newPanelHost(t, 500)
	ticket(h, "p", "done", "")
	ticket(h, "c1", "done", "p")
	ticket(h, "c2", "running", "p")
	clk.add(panelKeep)
	sweep(t, h)
	want(t, p, "c2", "p")

	ticket(h, "c2", "done", "p")
	clk.add(panelKeep - time.Minute)
	sweep(t, h)
	want(t, p, "c2", "p")

	clk.add(time.Minute)
	sweep(t, h)
	want(t, p)
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, id := range []string{"p", "c1", "c2"} {
		if h.panelRows[id].deleted.IsZero() {
			t.Fatalf("%s not marked deleted", id)
		}
	}
}

// A ticket that is live again comes back with its deleted parent; a new
// finished child of a deleted parent stays off the panel.
func TestPanelRowLiveAgainRestoresParent(t *testing.T) {
	h, p, clk := newPanelHost(t, 500)
	ticket(h, "p", "done", "")
	ticket(h, "c", "done", "p")
	clk.add(panelKeep)
	sweep(t, h)
	want(t, p)

	ticket(h, "late", "done", "p")
	want(t, p)

	ticket(h, "c", "running", "p")
	want(t, p, "c", "p")
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.panelRows["p"].deleted.IsZero() || !h.panelRows["c"].finished.IsZero() {
		t.Fatal("restored rows still marked deleted or finished")
	}
}

func (p *panelFake) row(id string) (PanelTask, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	r, ok := p.rows[id]
	return r, ok
}

func changeTicket(h *Host, id, state, parent, title string) {
	raw, _ := json.Marshal(map[string]any{"ticket": TicketChanged{ID: id, State: state, Parent: parent, Title: title}})
	h.ticketChanged(raw)
}

// A ticket that changes while the sweep removes its row, and again while
// its parent comes back, ends up on the panel as its newest change, not as
// a record read before it.
func TestPanelSweepKeepsNewerChangeDuringRemove(t *testing.T) {
	h, p, clk := newPanelHost(t, 500)
	ticket(h, "p", "done", "")
	ticket(h, "c", "done", "p")
	clk.add(panelKeep)

	var changes sync.WaitGroup
	later := func(title string) {
		changes.Add(1)
		go func() { defer changes.Done(); changeTicket(h, "c", "running", "p", title) }()
		time.Sleep(20 * time.Millisecond) // let the change reach the host
	}
	p.onRemove = func(string) {
		p.onRemove = nil
		later("c v2")
	}
	p.onUpsert = func(t PanelTask) {
		if t.ID == "p" {
			p.onUpsert = nil
			later("c v3")
		}
	}
	sweep(t, h)
	changes.Wait()
	want(t, p, "c", "p")
	if r, _ := p.row("c"); r.Title != "c v3" || r.State != "running" {
		t.Fatalf("panel shows %+v, want the newest change", r)
	}
	h.mu.Lock()
	for _, id := range []string{"p", "c"} {
		if !h.panelRows[id].deleted.IsZero() {
			h.mu.Unlock()
			t.Fatalf("%s still marked deleted while shown", id)
		}
	}
	h.mu.Unlock()

	// Finished again, both go once due.
	ticket(h, "c", "done", "p")
	clk.add(panelKeep)
	sweep(t, h)
	want(t, p)
}

// A live child whose deleted parent the panel refuses, here for its row
// limit, keeps the parent marked deleted, so a later change brings both
// back once there is room.
func TestPanelRestoreRetriedAfterRefusal(t *testing.T) {
	h, p, clk := newPanelHost(t, 2)
	ticket(h, "p", "done", "")
	ticket(h, "c", "done", "p")
	clk.add(panelKeep)
	sweep(t, h)
	want(t, p)
	ticket(h, "x", "running", "")
	ticket(h, "y", "running", "")

	ticket(h, "c", "running", "p")
	want(t, p, "x", "y") // the limit refused p, and c without it
	h.mu.Lock()
	if h.panelRows["p"].deleted.IsZero() || h.panelRows["c"].deleted.IsZero() {
		h.mu.Unlock()
		t.Fatal("refused rows lost their deleted marks")
	}
	h.mu.Unlock()

	p.mu.Lock()
	p.limit = 4
	p.mu.Unlock()
	ticket(h, "c", "running", "p")
	want(t, p, "c", "p", "x", "y")
}

// A row chosen by the sweep that turns live before its remove stays.
func TestPanelSweepSkipsRowLiveAgainBeforeRemove(t *testing.T) {
	h, p, clk := newPanelHost(t, 500)
	ticket(h, "a", "done", "")
	clk.add(panelKeep)
	h.mu.Lock()
	h.sweeping = true
	h.mu.Unlock()
	ticket(h, "a", "running", "")
	h.panelSweep([]string{"a"})
	want(t, p, "a")
}

package host

import (
	"context"
	"encoding/json"
	"net"
	"strings"
	"testing"

	"github.com/yiyiSmallti/precinct-dovetail/sdk/alcove-plugin-go/jsonrpc"
)

type planReviewer struct{ calls chan string }

func (p planReviewer) Notify(string, json.RawMessage) {}
func (p planReviewer) Request(_ context.Context, method string, raw json.RawMessage) (any, error) {
	var req struct {
		ID     string
		Change struct{ Kind string }
	}
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, err
	}
	p.calls <- method + "/" + req.ID + "/" + req.Change.Kind
	return map[string]bool{"applied": true}, nil
}

func TestIssuePlanInbox(t *testing.T) {
	for _, action := range []string{"start", "return"} {
		t.Run(action, func(t *testing.T) {
			var posts []Item
			h, _, _ := newPanelHost(t, 10)
			h.cfg.Post = func(_ context.Context, it Item) error { posts = append(posts, it); return nil }
			h.cfg.OrgListener = h.cfg.Listener
			active := true
			a, b := net.Pipe()
			defer b.Close()
			h.org = &orgSession{primary: &active, nc: a}
			h.st.OrgPrimary = &active
			tr := Trigger{ID: "trg_project_1", Source: "org", Human: true, Meta: map[string]any{"cloisterSource": "project", "kind": "issue.assigned", "title": "修复导航栏"}}
			for range 2 {
				if _, err := h.orgDeliver(tr, "turn"); err != nil {
					t.Fatal(err)
				}
			}
			if len(posts) != 1 || len(posts[0].Actions) != 0 || !strings.Contains(posts[0].Text, "修复导航栏") {
				t.Fatalf("receipt: %+v", posts)
			}
			id := posts[0].ID
			if err := h.Action(id, action); err == nil {
				t.Fatal("receipt allowed dispatch")
			}
			ticket := TicketChanged{ID: "ticket", Trigger: tr.ID, Title: "修复导航栏", State: "awaiting_start", StartPlan: "调整布局，验证窄屏菜单"}
			change := func(q TicketChanged) { raw, _ := json.Marshal(map[string]any{"ticket": q}); h.ticketChanged(raw) }
			child := ticket
			child.ID = "child"
			child.Parent = "ticket"
			change(child)
			change(ticket)
			change(ticket)
			if len(posts) != 2 || posts[1].ID != id || len(posts[1].Actions) != 2 || !strings.Contains(posts[1].Text, ticket.StartPlan) {
				t.Fatalf("plan: %+v", posts)
			}
			active = false
			if err := h.Action(id, action); err == nil {
				t.Fatal("inactive device allowed review")
			}
			active = true
			l, r := net.Pipe()
			defer r.Close()
			engine := &session{h: h, nc: l, attached: true}
			engine.conn = jsonrpc.New(l, l, engine)
			h.engine = engine
			calls := make(chan string, 2)
			peer := jsonrpc.New(r, r, planReviewer{calls})
			go peer.Serve(h.ctx)
			go engine.conn.Serve(h.ctx)
			if err := h.Action(id, action); err != nil {
				t.Fatal(err)
			}
			if got := <-calls; got != "plan.update/ticket/"+action {
				t.Fatal(got)
			}
			change(ticket)
			if len(posts) != 3 || len(posts[2].Actions) != 0 || posts[2].ID != id {
				t.Fatalf("resolution: %+v", posts)
			}
			if err := h.Action(id, action); err == nil || len(calls) != 0 {
				t.Fatal("duplicate review")
			}
		})
	}
}

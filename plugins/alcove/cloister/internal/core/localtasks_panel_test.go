package core

import (
	"context"
	"regexp"
	"strings"
	"testing"

	alcove "github.com/yiyiSmallti/precinct-dovetail/sdk/alcove-plugin-go"
)

// Alcove's task panel only takes button ids of [a-z0-9_-]{1,32}: a local
// task offer whose card buttons are "run:<ws>"/"cloud:<ws>" must still land
// on the panel, and its buttons must come back as the card's actions.
func TestLocalTaskPanelActionIDs(t *testing.T) {
	c, _, h, _ := setup(t, Config{Panel: true})
	lt := &LocalTask{ID: "asg_p", Title: "整理资料", TicketID: "tkt_p", State: "running"}
	c.mu.Lock()
	if c.st.LocalTasks == nil {
		c.st.LocalTasks = map[string]*LocalTask{}
	}
	c.st.LocalTasks[lt.ID] = lt
	c.mu.Unlock()
	ws := "0123456789ab"
	c.upsertLocalPanel(context.Background(), lt, "body", []alcove.CardAction{
		{ID: "run:" + ws, Label: "在「资料」里运行", Style: "primary"},
		{ID: "cloud:" + ws, Label: "派到云端（「资料」）"},
		{ID: "decline", Label: "拒绝", Style: "danger"},
	}, ws)
	h.mu.Lock()
	row, ok := h.tasks[localPanelID(lt.ID)]
	h.mu.Unlock()
	if !ok || len(row.Actions) != 3 {
		t.Fatalf("panel row: %+v", row)
	}
	valid := regexp.MustCompile(`^[a-z0-9_-]{1,32}$`)
	for _, a := range row.Actions {
		if !valid.MatchString(a.ID) {
			t.Fatalf("panel button id %q is not one Alcove accepts", a.ID)
		}
	}
	for _, a := range []string{"run_" + ws, "cloud_" + ws} {
		if ok, why := c.PanelTaskEdit(localPanelID(lt.ID), map[string]any{"action": a}); ok || !strings.Contains(why, "已经处理过") {
			t.Fatalf("%s on a running task: %v %q, want the card action's answer", a, ok, why)
		}
	}
}

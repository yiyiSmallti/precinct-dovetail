package core

import (
	"testing"

	"github.com/yiyiSmallti/precinct-dovetail/plugins/alcove/cloister/internal/cloister"
)

func TestIssueWorkflowFields(t *testing.T) {
	v := projectView{board: cloister.ProjectBoard{
		ViewerID: "author", Assignable: []string{},
		Members: []cloister.ProjectMember{{UserID: "worker"}, {UserID: "peer"}},
	}}
	field := func(id string, sections ...projectSection) *projectField {
		for _, s := range sections {
			for j := range s.Fields {
				if s.Fields[j].ID == id {
					return &s.Fields[j]
				}
			}
		}
		return nil
	}
	form, ok := v.newIssue()
	if !ok || field("assignee", form) != nil {
		t.Fatal("members must be able to submit without assigning")
	}
	i := cloister.Issue{ID: "i", State: "pending", Creator: "author"}
	if field("issue.assign:i", v.issueSections(i)...) != nil {
		t.Fatal("ordinary member can assign")
	}
	v.board.Assignable = []string{"worker"}
	form, _ = v.newIssue()
	for _, f := range []*projectField{field("assignee", form), field("issue_assignee", v.issueSections(i)...)} {
		if f == nil || len(f.Options) != 2 || f.Options[0].Value != "" || f.Options[1].Value != "worker" {
			t.Fatalf("bad department scope: %+v", f)
		}
	}
	i.State, i.Assignee = "blocked", "worker"
	if f := field("issue.assign:i", v.issueSections(i)...); f == nil || f.Label != "重试或改派" {
		t.Fatalf("missing retry for blocked issue: %+v", f)
	}
	i.State = "awaiting"
	if field("issue.revise:i", v.issueSections(i)...) != nil {
		t.Fatal("dispatcher can revise someone else's plan")
	}
	v.board.Assignable = []string{}
	v.board.ViewerID = "worker"
	if field("issue.revise:i", v.issueSections(i)...) == nil {
		t.Fatal("missing revision action")
	}
	i.State = "running"
	if field("issue.revise:i", v.issueSections(i)...) != nil {
		t.Fatal("already running")
	}
}

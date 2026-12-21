package core

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/yiyiSmallti/precinct-dovetail/plugins/alcove/cloister/internal/cloister"
)

// chatIssue makes the Issue the person typed as /issue in a chat (the daily
// plugin's chatissue.go hands it over the org link), as the 连廊 page's 新建
// Issue form would with its defaults: in the project the page has open (the
// only one, when the person is in one), assigned to the person, code into
// the project's first repository when it has one and an answer otherwise,
// reviewed after delivery when the form would. It runs as the person, like
// the form; the daily plugin calls it only for what the person typed.
func (c *Core) chatIssue(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
	var req struct {
		Title string `json:"title"`
		Body  string `json:"body"`
	}
	if err := json.Unmarshal(params, &req); err != nil {
		return nil, errors.New("命令读不懂")
	}
	title, body := strings.TrimSpace(req.Title), strings.TrimSpace(req.Body)
	switch {
	case title == "":
		return nil, errors.New("标题是空的")
	case utf8.RuneCountInString(title) > 300:
		return nil, errors.New("标题太长，300 字以内")
	}
	c.mu.Lock()
	selected := c.project.project.ID
	c.mu.Unlock()
	ctx, cancel := c.syncContext(ctx)
	defer cancel()
	view := projectView{loaded: true}
	if err := c.fetchProjectView(ctx, &view, selected); err != nil {
		return nil, errors.New("读不到项目：" + err.Error())
	}
	if view.project.ID == "" {
		return nil, errors.New("你还没有加入任何项目")
	}
	assignee := view.board.ViewerID
	if _, ok := view.findMember(assignee); !ok || !view.canAssign(assignee) {
		if view.board.Assignable == nil {
			return nil, errors.New("你在「" + view.project.Name + "」里不能给自己派 Issue，请在连廊里选负责人")
		}
		assignee = "" // 待分配: the org's bot suggests who
	}
	request := map[string]any{"title": title, "body": body, "assignee": assignee, "kind": "answer", "review": view.board.Assignable == nil}
	repo := ""
	if len(view.board.Repos) > 0 {
		repo = view.board.Repos[0].Repo
		request["kind"], request["repo"], request["review"] = "code", repo, true
	}
	var created struct {
		ID string `json:"id"`
	}
	client := c.client()
	err := c.call(ctx, func(token string) error {
		return client.ProjectMutation(ctx, token, http.MethodPost, request, &created, view.project.ID, "issues")
	})
	c.wakeProjects()
	if err != nil {
		if code := cloister.Status(err); code == http.StatusForbidden || code == http.StatusConflict || code == http.StatusBadRequest {
			return nil, errors.New("连廊没收下：" + err.Error())
		}
		return nil, err
	}
	who := ""
	if m, ok := view.findMember(assignee); ok {
		who = memberLabel(m)
	}
	return json.Marshal(map[string]string{"id": created.ID, "title": title, "project": view.project.Name,
		"assignee": who, "kind": request["kind"].(string), "repo": repo})
}

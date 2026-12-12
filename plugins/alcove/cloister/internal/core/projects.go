package core

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"time"

	"github.com/yiyiSmallti/precinct-dovetail/plugins/alcove/cloister/internal/cloister"
)

const ProjectsID = "cloister-projects"

type projectView struct {
	setup    repoSetup
	projects []cloister.Project
	project  cloister.Project
	board    cloister.ProjectBoard
	issue    string
	page     string // "" for the board, or one of the page* constants
	diffID   string
	diff     cloister.ProjectDiff
	loaded   bool
	status   string
	err      string
}

func (v projectView) findIssue(id string) (cloister.Issue, bool) {
	for _, issue := range v.board.Issues {
		if issue.ID == id {
			return issue, true
		}
	}
	return cloister.Issue{}, false
}

func (v projectView) findDelivery(id string) (cloister.Delivery, bool) {
	for _, delivery := range v.board.Deliveries {
		if delivery.ID == id && delivery.IssueID == v.issue {
			return delivery, true
		}
	}
	return cloister.Delivery{}, false
}

func (c *Core) wakeProjects() {
	select {
	case c.projectKick <- struct{}{}:
	default:
	}
}

func (c *Core) runProjects(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-c.projectKick:
			c.projectMu.Lock()
			c.mu.Lock()
			selected, approved := c.project.project.ID, c.st.DeviceState == "approved"
			c.mu.Unlock()
			if approved && ctx.Err() == nil {
				refresh, cancel := context.WithTimeout(ctx, 25*time.Second)
				c.loadProjectView(refresh, selected, "")
				cancel()
			}
			c.projectMu.Unlock()
		}
	}
}

// loadProjectView serializes with UI actions via projectMu. Membership wipe
// invalidates the snapshot even if an HTTP request was already in flight.
func (c *Core) loadProjectView(ctx context.Context, selected, status string) {
	c.mu.Lock()
	view, membership := c.project, c.syncCtx
	c.mu.Unlock()
	ctx, cancel := c.syncContext(ctx)
	defer cancel()
	view.status, view.err = status, ""
	if err := c.fetchProjectView(ctx, &view, selected); err != nil {
		view.err = "读取项目失败：" + err.Error()
	}
	c.mu.Lock()
	keep := c.syncCtx == membership && c.st.DeviceState == "approved"
	if keep {
		c.project = view
	}
	c.mu.Unlock()
	if keep {
		c.publishProjectPage()
	}
}

func (c *Core) fetchProjectView(ctx context.Context, view *projectView, selected string) error {
	client := c.client()
	err := c.call(ctx, func(token string) (err error) {
		view.projects, err = client.Projects(ctx, token)
		return err
	})
	old := view.project
	view.project, view.board, view.loaded = cloister.Project{}, cloister.ProjectBoard{}, false
	if err != nil {
		view.issue, view.diffID, view.diff = "", "", cloister.ProjectDiff{}
		return err
	}
	for _, p := range view.projects {
		if p.ID == selected {
			view.project = p
			break
		}
	}
	if view.project.ID == "" && len(view.projects) > 0 {
		view.project = view.projects[0]
	}
	if view.project.ID != old.ID {
		view.setup = repoSetup{}
		view.issue, view.page, view.diffID, view.diff = "", "", "", cloister.ProjectDiff{}
	}
	if view.project.ID == "" {
		view.loaded = true
		return nil
	}
	err = c.call(ctx, func(token string) (err error) {
		view.board, err = client.ProjectBoard(ctx, token, view.project.ID)
		return err
	})
	if err != nil {
		return err
	}
	view.loaded = true
	if _, ok := view.findIssue(view.issue); !ok {
		view.issue = ""
	}
	if _, ok := view.findDelivery(view.diffID); !ok {
		view.diffID, view.diff = "", cloister.ProjectDiff{}
	}
	return nil
}

func (c *Core) publishProjectPage() {
	c.uiMu.Lock()
	defer c.uiMu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := c.h.UIUpdate(ctx, ProjectsID, c.ProjectPage()); err != nil {
		c.logf("debug", "project page update: %v", err)
	}
}

func (c *Core) projectAction(ctx context.Context, action string, values map[string]any) error {
	c.projectMu.Lock()
	defer c.projectMu.Unlock()
	c.mu.Lock()
	view, approved, membership := c.project, c.st.DeviceState == "approved", c.syncCtx
	c.mu.Unlock()
	if !approved {
		if action == "project.refresh" || action == "project.select" || action == "issue.back" {
			c.publishProjectPage()
			return nil
		}
		return errors.New("加入组织且设备获批后可访问项目")
	}
	ctx, cancel := c.syncContext(ctx)
	defer cancel()
	input := func(key string) string {
		s, _ := values[key].(string)
		return strings.TrimSpace(s)
	}
	op, id, _ := strings.Cut(action, ":")
	projectID := view.project.ID
	method := http.MethodPost
	var body any
	var path []string
	var created cloister.Project
	var response any
	var status string
	switch op {
	case "project.refresh":
		c.loadProjectView(ctx, projectID, "")
		return nil
	case "project.select":
		if input("project_id") == newProjectID {
			c.mu.Lock()
			c.project.page, c.project.issue, c.project.status, c.project.err = pageNewProject, "", "", ""
			c.mu.Unlock()
			c.publishProjectPage()
			return nil
		}
		c.loadProjectView(ctx, input("project_id"), "")
		return nil
	case "project.create":
		name := input("project_name")
		if name == "" {
			return errors.New("请填写项目名称")
		}
		path, body, response, status = nil, map[string]string{"name": name}, &created, "项目已新建"
	case "project.member", "project.member.promote", "project.member.demote", "project.member.remove", "project.repo", "project.repoSetup", "project.repoCreate", "project.repoFinish", "project.auto_merge":
		if id != projectID || !view.loaded || view.project.Role != "owner" {
			return errors.New("只有当前项目的负责人可以管理成员、仓库和自动合并")
		}
		switch op {
		case "project.member":
			user := input("user_id")
			if user == "" {
				return errors.New("请填写组织成员 ID")
			}
			path, body, status = []string{id, "members"}, map[string]string{"user_id": user}, "成员 "+user+" 已添加"
		case "project.member.promote":
			user := input("promote_user_id")
			member, ok := view.findMember(user)
			if !ok || member.Role != "member" {
				return errors.New("请选择要设为管理员的项目成员")
			}
			method, path, body, status = http.MethodPatch, []string{id, "members", user},
				map[string]string{"role": "owner"}, "已将 "+memberLabel(member)+" 设为管理员"
		case "project.member.demote":
			user := input("demote_user_id")
			member, ok := view.findMember(user)
			if !ok || member.Role != "owner" {
				return errors.New("请选择要取消管理员的项目成员")
			}
			owners := 0
			for _, m := range view.board.Members {
				if m.Role == "owner" {
					owners++
				}
			}
			if owners <= 1 {
				return errors.New("项目至少需要保留一位管理员")
			}
			method, path, body, status = http.MethodPatch, []string{id, "members", user},
				map[string]string{"role": "member"}, "已取消 "+memberLabel(member)+" 的管理员权限"
		case "project.member.remove":
			user := input("remove_user_id")
			member, ok := view.findMember(user)
			if !ok || member.Role != "member" {
				return errors.New("请选择要移除的普通项目成员")
			}
			method, path, status = http.MethodDelete, []string{id, "members", user}, "成员 "+memberLabel(member)+" 已移除"
		case "project.repoSetup", "project.repoCreate", "project.repoFinish":
			return c.setupRepository(ctx, view, op, values)
		case "project.repo":
			owner, repo := input("repo_owner"), input("repo_name")
			if owner == "" || repo == "" || strings.ContainsAny(owner+repo, "/\\") {
				return errors.New("请分别填写 Gitea 仓库的所有者与仓库名称")
			}
			request := map[string]string{"owner": owner, "repo": repo}
			if reviewer := input("repo_reviewer"); reviewer != "" {
				request["reviewer"] = reviewer
			}
			path, body, status = []string{id, "repos"}, request, "Gitea 仓库已绑定"
		case "project.auto_merge":
			autoMerge, ok := values["auto_merge"].(bool)
			if !ok {
				return errors.New("请选择项目的自动合并设置")
			}
			method, path, body, status = http.MethodPatch, []string{id},
				map[string]bool{"auto_merge": autoMerge}, "自动合并设置已保存"
		}
	case "issue.create", "issue.propose":
		if id != projectID || !view.loaded {
			return errors.New("项目已切换，请重新打开看板")
		}
		title, assignee, kind := input("title"), input("assignee"), input("kind")
		if title == "" {
			return errors.New("请填写标题")
		}
		if _, ok := view.findMember(assignee); (assignee != "" && (!ok || !view.canAssign(assignee))) || (assignee == "" && view.board.Assignable == nil) {
			return errors.New("请选择可分配的项目成员")
		}
		review, _ := values["review"].(bool)
		request := map[string]any{"title": title, "body": input("body"), "assignee": assignee, "kind": kind, "review": review}
		switch kind {
		case "file", "answer":
		case "code":
			repo := input("repo")
			if !view.hasRepo(repo) {
				return errors.New("请选择项目已绑定的 Gitea 仓库")
			}
			request["repo"], request["review"] = repo, true
		default:
			return errors.New("请选择交付类型")
		}
		path, body, status = []string{id, "issues"}, request, "Issue 已新建"
		decision := input("decision_id")
		if op == "issue.propose" {
			if decision == "" {
				return errors.New("请填写已有的决策 ID")
			}
			request["decision_id"], status = decision, "提议已创建，等待确认分派"
		} else if decision != "" {
			return errors.New("已填写决策 ID，请点击「创建待确认提议」")
		}
	case "project.page", "issue.open", "issue.back", "issue.diff", "issue.pr", "file.before", "file.after", "file.compare":
		if !view.loaded {
			return errors.New("请刷新项目看板")
		}
		switch op {
		case "project.page":
			if _, lane := lanePage(id); id != pageNewIssue && id != pageSettings && !lane {
				return fmt.Errorf("未知的项目页 %q", id)
			}
			view.page, view.issue, view.diffID, view.diff = id, "", "", cloister.ProjectDiff{}
		case "issue.open":
			if _, ok := view.findIssue(id); !ok {
				return errors.New("这条 Issue 已不在当前项目")
			}
			view.issue, view.page, view.diffID, view.diff = id, "", "", cloister.ProjectDiff{}
		case "issue.back":
			view.issue, view.page, view.diffID, view.diff = "", "", "", cloister.ProjectDiff{}
		case "issue.pr":
			delivery, ok := view.findDelivery(id)
			if !ok || delivery.Kind != "code" {
				return errors.New("找不到代码交付单")
			}
			return c.openProjectPR(delivery.Reference.URL)
		case "issue.diff":
			delivery, ok := view.findDelivery(id)
			if !ok || delivery.Kind != "file" || delivery.Reference.ProposalID == "" {
				return errors.New("这份交付单没有文件差异")
			}
			client := c.client()
			if err := c.call(ctx, func(token string) (err error) {
				view.diff, err = client.ProjectDiff(ctx, token, projectID, id)
				return err
			}); err != nil {
				return err
			}
			view.diffID = id
		case "file.compare":
			if err := c.compareProjectOffice(ctx, membership, view, id); err != nil {
				return err
			}
			status = "已打开 Quire 前后版本预览"
		case "file.before", "file.after":
			side := strings.TrimPrefix(op, "file.")
			path, err := c.saveProjectFile(ctx, membership, view, side, id)
			if err != nil {
				return err
			}
			status = "文件已保存：" + path
			if quireProjectFile(path) {
				if err := c.openQuirePreview(ctx, filepath.Base(path), []officeVersion{{projectVersionLabel(side), path}}); err != nil {
					status += "\n打开 Quire 预览失败：" + err.Error()
				}
			} else if previewableProjectFile(path) && c.cfg.OpenURL != nil {
				if err := c.cfg.OpenURL(projectFileURL(path)); err != nil {
					status += "\n打开预览失败：" + err.Error()
				}
			}
		}
		c.mu.Lock()
		keep := c.syncCtx == membership && c.st.DeviceState == "approved"
		if keep {
			view.status = status
			c.project = view
		}
		c.mu.Unlock()
		if keep {
			c.publishProjectPage()
		}
		return nil
	default:
		issue, ok := view.findIssue(view.issue)
		if !view.loaded || !ok {
			return errors.New("请先打开要操作的 Issue")
		}
		path = []string{projectID, "issues", issue.ID}
		switch op {
		case "issue.comment":
			if id != issue.ID || input("comment") == "" || issueFinished(issue) {
				return errors.New("请在当前 Issue 填写评论")
			}
			path, body, status = append(path, "comments"), map[string]string{"text": input("comment")}, "评论已提交"
		case "issue.confirm":
			if id != issue.ID || issue.State != "proposed" {
				return errors.New("请打开待确认的提议")
			}
			path, body, status = append(path, "confirm"), map[string]string{}, "提议已确认"
		case "issue.revise":
			if id != issue.ID || issue.State != "awaiting" || issue.Assignee == "" || issue.Assignee != view.board.ViewerID || input("plan_feedback") == "" {
				return errors.New("请在当前待审核的 Issue 中填写修改意见")
			}
			path, body, status = append(path, "revise-plan"), map[string]any{"text": input("plan_feedback"), "generation": issue.Generation}, "已请 Index 重拟方案"
		case "issue.assign":
			assignee := input("issue_assignee")
			if _, ok := view.findMember(assignee); id != issue.ID || !ok || !view.canAssign(assignee) || issueFinished(issue) || issue.State == "proposed" {
				return errors.New("请为当前未结束的 Issue 选择负责人")
			}
			if assignee == issue.Assignee && issue.State != "pending" && issue.State != "blocked" {
				return errors.New("请选择新的负责人")
			}
			path, body, status = append(path, "assign"), map[string]string{"assignee": assignee}, "负责人已更新"
		case "issue.close":
			if id != issue.ID || issueFinished(issue) {
				return errors.New("这条 Issue 已结束或已切换")
			}
			reason := input("close_reason")
			if reason == "" {
				return errors.New("请填写关闭原因")
			}
			path, body, status = append(path, "close"), map[string]string{"reason": reason}, "Issue 已关闭"
		case "issue.approve", "issue.changes_requested", "issue.reject":
			delivery, ok := view.findDelivery(id)
			review := strings.TrimPrefix(op, "issue.")
			if ok && delivery.Kind == "code" {
				return errors.New("请在 Gitea 的 PR 页面评审代码交付")
			}
			if !ok || !reviewable(issue, delivery) {
				return errors.New("这份交付单已更新，请刷新后评审")
			}
			for _, other := range view.board.Deliveries {
				if other.IssueID == issue.ID && other.Round > delivery.Round {
					return errors.New("这份交付单已更新，请评审最新一轮")
				}
			}
			comment := input("review_text")
			if review == "changes_requested" && comment == "" {
				return errors.New("请填写要求修改的内容")
			}
			path, body, status = append(path, "reviews"), map[string]string{
				"action": review, "text": comment, "delivery_id": delivery.ID,
			}, "评审已提交"
		default:
			return fmt.Errorf("未知的项目操作 %q", action)
		}
	}
	client := c.client()
	if err := c.call(ctx, func(token string) error {
		return client.ProjectMutation(ctx, token, method, body, response, path...)
	}); err != nil {
		if code := cloister.Status(err); code == http.StatusConflict || code == http.StatusForbidden || code == http.StatusNotFound {
			c.wakeProjects()
		}
		return err
	}
	if created.ID != "" {
		projectID = created.ID
	}
	// A form page that did its job gives way to the board.
	if op == "project.create" || op == "issue.create" || op == "issue.propose" {
		c.mu.Lock()
		c.project.page = ""
		c.mu.Unlock()
	}
	c.loadProjectView(ctx, projectID, status)
	return nil
}

func (v projectView) findMember(id string) (cloister.ProjectMember, bool) {
	for _, member := range v.board.Members {
		if id != "" && member.UserID == id {
			return member, true
		}
	}
	return cloister.ProjectMember{}, false
}

func (v projectView) hasRepo(repo string) bool {
	for _, option := range v.board.Repos {
		if repo != "" && option.Repo == repo {
			return true
		}
	}
	return false
}

func issueFinished(issue cloister.Issue) bool {
	return issue.State == "closed" || issue.State == "completed"
}

func reviewable(issue cloister.Issue, delivery cloister.Delivery) bool {
	return delivery.Kind != "code" && issue.State == "review" && delivery.State == "open" &&
		(delivery.Generation == 0 || delivery.Generation == issue.Generation)
}

func (c *Core) openProjectPR(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" || u.User != nil {
		return errors.New("交付单没有有效的 Gitea PR 链接")
	}
	if c.cfg.OpenURL == nil {
		return errors.New("请复制交付单上的 PR 链接到浏览器")
	}
	return c.cfg.OpenURL(u.String())
}

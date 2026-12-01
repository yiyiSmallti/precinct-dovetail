package core

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/yiyiSmallti/precinct-dovetail/plugins/alcove/cloister/internal/cloister"
)

type projectSection struct {
	Title       string         `json:"title,omitempty"`
	Description string         `json:"description,omitempty"`
	Fields      []projectField `json:"fields,omitempty"`
}

type projectField struct {
	ID      string          `json:"id"`
	Type    string          `json:"type"`
	Label   string          `json:"label"`
	Help    string          `json:"help,omitempty"`
	Style   string          `json:"style,omitempty"`
	Value   any             `json:"value,omitempty"`
	Options []projectOption `json:"options,omitempty"`
}

type projectOption struct {
	Value string `json:"value"`
	Label string `json:"label"`
}

func projectButton(id, label, style string) projectField {
	return projectField{ID: id, Type: "button", Label: label, Style: style}
}

var projectColumns = []projectOption{
	{"proposed", "提议"}, {"pending", "待分派"}, {"assigned", "已分派"}, {"running", "进行中"},
	{"waiting", "等人"}, {"blocked", "受阻"}, {"review", "评审中"}, {"completed", "已完成"}, {"closed", "已关闭"},
}

var deliveryKinds = []projectOption{{"answer", "答复"}, {"file", "文件"}, {"code", "代码"}}

var deliveryStates = map[string]string{
	"open": "待评审", "changes_requested": "已要求修改", "approved": "已批准", "merged": "已采纳", "closed": "已关闭",
}

func optionLabel(options []projectOption, value string) string {
	for _, o := range options {
		if o.Value == value {
			return o.Label
		}
	}
	return value
}

func memberLabel(m cloister.ProjectMember) string {
	if m.DisplayName != "" && m.DisplayName != m.UserID {
		return m.DisplayName + "（" + m.UserID + "）"
	}
	return m.UserID
}

// ProjectPage uses Alcove's existing settings_page protocol. Each state
// has a section, with a separate issue view for long content and actions.
func (c *Core) ProjectPage() map[string]any {
	c.mu.Lock()
	view, state := c.project, c.st.DeviceState
	c.mu.Unlock()
	sections := view.sections(state)
	return map[string]any{"id": ProjectsID, "type": "settings_page", "title": "项目", "submit": false, "sections": sections}
}

func (v projectView) sections(state string) []projectSection {
	if state != "approved" {
		description := "请先在「组织」页加入组织，待本设备获批后访问项目。"
		if state == "pending" {
			description = "本设备正在等待管理员批准。"
		}
		return []projectSection{{Description: description}}
	}
	status := strings.TrimSpace(strings.Join([]string{v.status, v.err}, "\n"))
	if status == "" && !v.loaded {
		status = "正在读取项目…"
	}
	nav := projectSection{Description: status, Fields: []projectField{projectButton("project.refresh", "刷新看板", "")}}
	if len(v.projects) > 0 {
		options := make([]projectOption, 0, len(v.projects))
		for _, project := range v.projects {
			options = append(options, projectOption{project.ID, project.Name})
		}
		nav.Fields = append(nav.Fields, projectField{ID: "project_id", Type: "select", Label: "项目",
			Value: v.project.ID, Options: options}, projectButton("project.select", "打开项目", ""))
	}
	sections := []projectSection{nav}
	if !v.loaded {
		return sections
	}
	if issue, ok := v.findIssue(v.issue); ok {
		return append(sections, v.issueSections(issue)...)
	}
	if v.project.ID != "" {
		sections = append(sections, v.boardSections()...)
		if v.project.Role == "owner" {
			sections = append(sections, v.projectManagement()...)
		}
	} else {
		sections = append(sections, projectSection{Description: "你还没有加入项目。"})
	}
	return append(sections, projectSection{Title: "新建项目", Fields: []projectField{
		{ID: "project_name", Type: "text", Label: "项目名称"}, projectButton("project.create", "新建项目", "primary"),
	}})
}

func (v projectView) boardSections() []projectSection {
	var sections []projectSection
	var members []string
	counts := make(map[string]int, len(v.board.Load))
	for _, load := range v.board.Load {
		counts[load.UserID] = load.Count
	}
	for _, m := range v.board.Members {
		role := "成员"
		if m.Role == "owner" {
			role = "负责人"
		}
		members = append(members, fmt.Sprintf("%s · %s · %d 项已分派或进行中", memberLabel(m), role, counts[m.UserID]))
	}
	if len(members) > 0 {
		sections = append(sections, projectSection{Title: "成员与负载", Description: strings.Join(members, "\n")})
	}
	if len(v.board.Issues) == 0 {
		sections = append(sections, projectSection{Description: "本项目暂无 Issue。"})
	} else {
		byState := make(map[string][]projectField, len(projectColumns))
		for _, issue := range v.board.Issues {
			if optionLabel(projectColumns, issue.State) == issue.State {
				issue.State = ""
			}
			label := issue.Title + " · " + v.memberName(issue.Assignee)
			byState[issue.State] = append(byState[issue.State], projectButton("issue.open:"+issue.ID, label, ""))
		}
		for _, col := range projectColumns {
			fields := byState[col.Value]
			sections = append(sections, projectSection{Title: fmt.Sprintf("%s · %d", col.Label, len(fields)), Fields: fields})
		}
		if fields := byState[""]; len(fields) > 0 {
			sections = append(sections, projectSection{Title: "其他状态", Fields: fields})
		}
	}
	people := v.memberOptions()
	if len(people) == 0 {
		return sections
	}
	fields := []projectField{
		{ID: "title", Type: "text", Label: "标题"},
		{ID: "body", Type: "textarea", Label: "说明"},
		{ID: "assignee", Type: "select", Label: "负责人", Options: append([]projectOption{{"", "选择成员"}}, people...)},
		{ID: "review", Type: "toggle", Label: "需要评审", Value: true, Help: "代码交付始终需要在 Gitea 评审。"},
	}
	kinds := deliveryKinds[:2]
	if len(v.board.Repos) != 0 {
		kinds = deliveryKinds
	}
	fields = append(fields, projectField{ID: "kind", Type: "select", Label: "交付类型", Options: kinds})
	if len(v.board.Repos) != 0 {
		repos := []projectOption{{"", "选择仓库（仅代码类）"}}
		for _, r := range v.board.Repos {
			label := r.Repo
			if r.Reviewer != "" {
				label += " · 评审人 " + r.Reviewer
			}
			repos = append(repos, projectOption{r.Repo, label})
		}
		fields = append(fields, projectField{ID: "repo", Type: "select", Label: "Gitea 仓库", Options: repos})
	}
	fields = append(fields,
		projectField{ID: "decision_id", Type: "text", Label: "已有决策 ID",
			Help: "凭总 Bot 提供的决策 ID 创建提议，确认后再分派。"},
		projectButton("issue.create:"+v.project.ID, "创建 Issue", "primary"),
		projectButton("issue.propose:"+v.project.ID, "创建待确认提议", ""))
	return append(sections, projectSection{Title: "新建 Issue", Fields: fields})
}

func (v projectView) projectManagement() []projectSection {
	id := v.project.ID
	membership := projectSection{Title: "管理项目成员", Fields: []projectField{
		{ID: "user_id", Type: "text", Label: "组织成员 ID"},
		projectButton("project.member:"+id, "添加成员", ""),
	}}
	options := []projectOption{{"", "选择成员"}}
	for _, member := range v.board.Members {
		if member.Role == "member" {
			options = append(options, projectOption{member.UserID, memberLabel(member)})
		}
	}
	if len(options) > 1 {
		membership.Fields = append(membership.Fields,
			projectField{ID: "remove_user_id", Type: "select", Label: "要移除的成员", Options: options},
			projectButton("project.member.remove:"+id, "移除成员", "danger"))
	}
	repository := projectSection{Title: "绑定 Gitea 仓库", Fields: []projectField{
		{ID: "repo_owner", Type: "text", Label: "Gitea 所有者"},
		{ID: "repo_name", Type: "text", Label: "Gitea 仓库名称"},
		{ID: "repo_reviewer", Type: "text", Label: "评审人 Gitea 用户名（可选）"},
		projectButton("project.repo:"+id, "绑定仓库", ""),
	}}
	merge := projectSection{Title: "自动合并", Fields: []projectField{
		{ID: "auto_merge", Type: "toggle", Label: "启用项目自动合并", Value: v.project.AutoMerge,
			Help: "自动合并受组织策略与 Gitea 分支保护限制。"},
		projectButton("project.auto_merge:"+id, "保存自动合并设置", ""),
	}}
	return []projectSection{membership, repository, merge}
}

func (v projectView) memberOptions() []projectOption {
	fields := make([]projectOption, 0, len(v.board.Members))
	for _, m := range v.board.Members {
		fields = append(fields, projectOption{m.UserID, memberLabel(m)})
	}
	return fields
}

func (v projectView) memberName(id string) string {
	for _, m := range v.board.Members {
		if id == m.UserID && m.DisplayName != "" {
			return m.DisplayName
		}
	}
	return id
}

func (v projectView) issueSections(issue cloister.Issue) []projectSection {
	facts := []string{optionLabel(projectColumns, issue.State), optionLabel(deliveryKinds, issue.Kind),
		"创建人：" + v.memberName(issue.Creator), "负责人：" + v.memberName(issue.Assignee)}
	if issue.Review {
		facts = append(facts, "需要评审")
	}
	if issue.Repo != "" {
		facts = append(facts, issue.Repo)
	}
	if issue.TicketID != "" {
		facts = append(facts, "Ticket "+issue.TicketID)
	}
	description := strings.Join(facts, " · ")
	if issue.Body != "" {
		description += "\n\n" + issue.Body
	}
	if issue.Anomaly != "" {
		description += "\n\n异常：" + issue.Anomaly
	}
	sections := []projectSection{{Title: issue.Title, Description: description, Fields: []projectField{
		projectButton("issue.back", "返回看板", ""),
	}}}
	var latest *cloister.Delivery
	for j := len(v.board.Deliveries) - 1; j >= 0; j-- {
		delivery := v.board.Deliveries[j]
		if delivery.IssueID != issue.ID {
			continue
		}
		sections = append(sections, deliverySection(delivery))
		if latest == nil || delivery.Round > latest.Round {
			latest = &delivery
		}
	}
	if v.diffID != "" {
		sections = append(sections, projectDiffSections(v.diff)...)
	}
	if latest != nil && reviewable(issue, *latest) {
		id := latest.ID
		fields := []projectField{
			{ID: "review_text", Type: "textarea", Label: "评审意见"},
			projectButton("issue.approve:"+id, "批准", "primary"),
			projectButton("issue.changes_requested:"+id, "要求修改", ""),
			projectButton("issue.reject:"+id, "拒绝", "danger"),
		}
		sections = append(sections, projectSection{Title: "评审", Fields: fields})
	}
	if !issueFinished(issue) {
		fields := []projectField{
			{ID: "comment", Type: "textarea", Label: "评论"},
			projectButton("issue.comment:"+issue.ID, "提交评论", ""),
		}
		if issue.State == "proposed" {
			fields = append(fields, projectButton("issue.confirm:"+issue.ID, "确认提议并分派", "primary"))
		} else {
			fields = append(fields,
				projectField{ID: "issue_assignee", Type: "select", Label: "负责人", Value: issue.Assignee, Options: v.memberOptions()},
				projectButton("issue.assign:"+issue.ID, "改派", ""))
		}
		fields = append(fields, projectField{ID: "close_reason", Type: "textarea", Label: "关闭原因"},
			projectButton("issue.close:"+issue.ID, "关闭 Issue", "danger"))
		sections = append(sections, projectSection{Title: "Issue 操作", Fields: fields})
	}
	return append(sections, v.timeline(issue.ID)...)
}

func deliverySection(d cloister.Delivery) projectSection {
	ref := d.Reference
	state := deliveryStates[d.State]
	if state == "" {
		state = d.State
	}
	s := projectSection{Title: fmt.Sprintf("第 %d 轮 · %s交付 · %s", d.Round, optionLabel(deliveryKinds, d.Kind), state)}
	switch d.Kind {
	case "answer":
		s.Description = ref.Text
		if len(ref.Sources) != 0 {
			s.Description += "\n\n来源\n" + strings.Join(ref.Sources, "\n")
		}
	case "file":
		if ref.Note != "" {
			s.Description = ref.Note + "\n"
		}
		s.Description += strings.Join(ref.Paths, "\n")
		if ref.ProposalID != "" {
			s.Fields = append(s.Fields, projectButton("issue.diff:"+d.ID, "查看文件差异", ""))
		}
	case "code":
		ci := d.CI
		if ci == "" {
			ci = "等待状态"
		}
		s.Description = fmt.Sprintf("%s · PR #%d\n分支：%s · CI：%s\n请在 Gitea 的 PR 中评审代码交付。", ref.Repo, ref.PR, ref.Branch, ci)
		if ref.URL != "" {
			s.Description += "\n" + ref.URL
			s.Fields = append(s.Fields, projectButton("issue.pr:"+d.ID, "在 Gitea 打开 PR", "primary"))
		}
	}
	return s
}

var eventLabels = map[string]string{
	"created": "新建", "proposed": "提议", "confirmed": "确认", "comment": "评论", "reassigned": "改派",
	"unassigned": "退回待分派", "approved": "批准", "changes_requested": "要求修改", "rejected": "拒绝",
	"withdrawn": "关闭", "merged": "采纳", "closed": "关闭", "ci": "CI 更新", "ci_failed": "CI 失败",
	"delivery": "交付", "assigned": "已分派", "running": "开始执行", "waiting": "等人", "blocked": "受阻",
}

func (v projectView) timeline(issueID string) []projectSection {
	var events []string
	for j := len(v.board.Events) - 1; j >= 0; j-- {
		ev := v.board.Events[j]
		if ev.IssueID != issueID {
			continue
		}
		label := eventLabels[ev.Event]
		if label == "" {
			label = ev.Event
		}
		line := strings.Join([]string{ev.At, v.memberName(ev.Actor), label, optionLabel(projectColumns, ev.State)}, " · ")
		var details struct {
			Text     string `json:"text"`
			Reason   string `json:"reason"`
			Assignee string `json:"assignee"`
		}
		_ = json.Unmarshal(ev.Detail, &details)
		for _, detail := range []string{details.Text, details.Reason, v.memberName(details.Assignee)} {
			if detail != "" {
				line += "\n" + detail
			}
		}
		events = append(events, line)
	}
	if len(events) == 0 {
		return nil
	}
	return []projectSection{{Title: "Issue 时间线", Description: strings.Join(events, "\n\n")}}
}

func projectDiffSections(diff cloister.ProjectDiff) []projectSection {
	description := fmt.Sprintf("基线版本 %d · %d 个变更文件", diff.Parent, len(diff.Files))
	if diff.Revision != nil {
		description += fmt.Sprintf(" · 已写回版本 %d", *diff.Revision)
	}
	sections := []projectSection{{Title: "文件差异", Description: description}}
	for _, file := range diff.Files {
		change := map[string]string{"added": "新增", "modified": "修改", "deleted": "删除"}[file.Change]
		section := projectSection{Title: file.Path + " · " + change}
		if file.Lines != nil {
			var lines strings.Builder
			for _, line := range file.Lines {
				prefix := map[string]string{"add": "+ ", "remove": "- ", "context": "  "}[line.Op]
				lines.WriteString(prefix + strings.TrimSuffix(line.Line, "\n") + "\n")
			}
			section.Description = lines.String()
		}
		if quireProjectFile(file.Path) && file.Before != nil && file.After != nil {
			section.Fields = append(section.Fields, projectButton("file.compare:"+file.Path, "用 Quire 并排预览", "primary"))
		}
		if file.Before != nil {
			label := "下载交付前版本"
			if previewableProjectFile(file.Path) {
				label = "预览交付前版本"
			}
			section.Fields = append(section.Fields, projectButton("file.before:"+file.Path, label, ""))
		}
		if file.After != nil {
			label := "下载交付后版本"
			if previewableProjectFile(file.Path) {
				label = "预览交付后版本"
			}
			section.Fields = append(section.Fields, projectButton("file.after:"+file.Path, label, ""))
		}
		sections = append(sections, section)
	}
	return sections
}

package core

import (
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/yiyiSmallti/precinct-dovetail/plugins/alcove/cloister/internal/cloister"
)

// The project page uses Alcove's settings_page v1.1 flow layout: a hero,
// a board of lanes, and the forms split into a main column and an aside.

type projectSection struct {
	Title       string         `json:"title,omitempty"`
	Caption     string         `json:"caption,omitempty"`
	Description string         `json:"description,omitempty"`
	Display     string         `json:"display,omitempty"`
	Place       string         `json:"place,omitempty"`
	Tone        string         `json:"tone,omitempty"`
	Chips       []projectChip  `json:"chips,omitempty"`
	Lanes       []projectLane  `json:"lanes,omitempty"`
	Entries     []projectEntry `json:"entries,omitempty"`
	Lines       []projectLine  `json:"lines,omitempty"`
	Fields      []projectField `json:"fields,omitempty"`
}

type projectField struct {
	ID          string          `json:"id"`
	Type        string          `json:"type"`
	Label       string          `json:"label"`
	Help        string          `json:"help,omitempty"`
	Placeholder string          `json:"placeholder,omitempty"`
	Style       string          `json:"style,omitempty"`
	Action      string          `json:"action,omitempty"`
	Value       any             `json:"value,omitempty"`
	Options     []projectOption `json:"options,omitempty"`
}

type projectOption struct {
	Value string `json:"value"`
	Label string `json:"label"`
}

type projectChip struct {
	Label string `json:"label"`
	Tone  string `json:"tone,omitempty"`
}

type projectLane struct {
	Title string        `json:"title"`
	Tone  string        `json:"tone,omitempty"`
	Empty string        `json:"empty,omitempty"`
	Count *int          `json:"count,omitempty"`
	Items []projectItem `json:"items"`
}

type projectItem struct {
	ID      string        `json:"id"`
	Title   string        `json:"title"`
	Caption string        `json:"caption,omitempty"`
	Person  string        `json:"person,omitempty"`
	Note    string        `json:"note,omitempty"`
	Tone    string        `json:"tone,omitempty"`
	Chips   []projectChip `json:"chips,omitempty"`
}

type projectEntry struct {
	Title   string        `json:"title"`
	Caption string        `json:"caption,omitempty"`
	Text    string        `json:"text,omitempty"`
	Person  string        `json:"person,omitempty"`
	Tone    string        `json:"tone,omitempty"`
	Chips   []projectChip `json:"chips,omitempty"`
}

type projectLine struct {
	Op   string `json:"op"`
	Text string `json:"text"`
}

func projectButton(id, label, style string) projectField {
	return projectField{ID: id, Type: "button", Label: label, Style: style}
}

// issueStates are the states an Issue moves through, each with its label
// and tone.
var issueStates = map[string]projectChip{
	"proposed": {"待确认提议", "accent"}, "pending": {"待分派", ""}, "assigned": {"已分派", ""},
	"running": {"进行中", "running"}, "waiting": {"等人回复", "waiting"}, "blocked": {"受阻", "danger"},
	"review": {"评审中", "accent"}, "completed": {"已完成", "done"}, "closed": {"已关闭", ""},
}

func stateChip(state string) projectChip {
	if chip, ok := issueStates[state]; ok {
		return chip
	}
	return projectChip{Label: state}
}

// projectLanes groups the nine states into the five a person acts on.
var projectLanes = []struct {
	title, tone, empty string
	states             []string
	plain              string // the lane's usual state, which its cards don't repeat
}{
	{"待开始", "", "没有等待开始的 Issue", []string{"proposed", "pending"}, "pending"},
	{"进行中", "running", "没有在做的 Issue", []string{"assigned", "running"}, "running"},
	{"卡住了", "danger", "没有卡住的 Issue", []string{"waiting", "blocked"}, ""},
	{"待评审", "waiting", "没有等评审的交付", []string{"review"}, "review"},
	{"已结束", "done", "还没有结束的 Issue", []string{"completed", "closed"}, "completed"},
}

var deliveryKinds = []projectOption{{"answer", "答复"}, {"file", "文件"}, {"code", "代码"}}

var deliveryStates = map[string]projectChip{
	"open": {"待评审", "accent"}, "changes_requested": {"已要求修改", "waiting"}, "approved": {"已批准", "done"},
	"merged": {"已采纳", "done"}, "closed": {"已关闭", ""},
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

// ProjectPage is the projects page: the board, or one Issue's workflow.
func (c *Core) ProjectPage() map[string]any {
	c.mu.Lock()
	view, state := c.project, c.st.DeviceState
	c.mu.Unlock()
	sections := view.sections(state)
	return map[string]any{"id": ProjectsID, "type": "settings_page", "title": "项目", "submit": false, "layout": "wide", "sections": sections}
}

// Pages of the projects view: the board itself, and one page per job so the
// board stays a board.
const (
	pageNewIssue   = "new-issue"
	pageSettings   = "settings"
	pageNewProject = "new-project"
	newProjectID   = "__new__"
)

func (v projectView) sections(state string) []projectSection {
	if state != "approved" {
		description := "先在「组织」页加入组织，本设备获批后就能在这里看到项目。"
		if state == "pending" {
			description = "本设备正在等待组织管理员批准，批准后这里会显示你参与的项目。"
		}
		return []projectSection{{Display: "hero", Title: "项目", Description: description}}
	}
	if issue, ok := v.findIssue(v.issue); ok && v.loaded {
		return v.issueSections(issue)
	}
	hero := projectSection{Display: "hero", Title: "项目"}
	v.notice(&hero)
	if !v.loaded {
		if hero.Caption == "" {
			hero.Caption, hero.Tone = "正在读取项目…", "running"
		}
		// A failed read keeps a way to try again.
		hero.Fields = []projectField{projectButton("project.refresh", "重新读取", "")}
		return []projectSection{hero}
	}
	if v.project.ID == "" || v.page == pageNewProject {
		return v.newProject(hero)
	}
	switch v.page {
	case pageNewIssue:
		if form, ok := v.newIssue(); ok {
			hero.Title, hero.Description = "新建 Issue", "在「"+v.project.Name+"」里派一项工作给成员的 bot。"
			hero.Fields = []projectField{projectButton("issue.back", "返回看板", "")}
			return []projectSection{hero, form, deliveryGuide()}
		}
	case "repo-setup":
		if v.project.Role == "owner" && v.setup.Owner.ID > 0 {
			return v.repositoryForm(hero)
		}
	case pageSettings:
		return v.settings(hero)
	}
	if lane, ok := lanePage(v.page); ok {
		section := v.lanes(lane)
		hero.Title = projectLanes[lane].title
		hero.Description = fmt.Sprintf("「%s」里%s的 %d 条 Issue，最近有变化的在前。", v.project.Name, projectLanes[lane].title, len(section.Lanes[0].Items))
		hero.Fields = []projectField{projectButton("issue.back", "返回看板", "")}
		return []projectSection{hero, section}
	}
	options := make([]projectOption, 0, len(v.projects)+1)
	for _, project := range v.projects {
		options = append(options, projectOption{project.ID, project.Name})
	}
	people := "成员与设置"
	if v.project.Role != "owner" {
		people = "成员"
	}
	hero.Title = v.project.Name
	hero.Chips, hero.Description = v.projectFacts()
	hero.Fields = []projectField{
		{ID: "project_id", Type: "select", Label: "切换项目", Value: v.project.ID, Action: "project.select",
			Options: append(options, projectOption{newProjectID, "新建项目…"})},
		projectButton("project.refresh", "刷新", ""),
		projectButton("project.page:"+pageSettings, people, ""),
	}
	if len(v.board.Members) > 0 {
		hero.Fields = append(hero.Fields, projectButton("project.page:"+pageNewIssue, "新建 Issue", "primary"))
	}
	return []projectSection{hero, v.lanes(-1)}
}

// lanePage is the lane a "lane-<n>" page shows.
func lanePage(page string) (int, bool) {
	n, err := strconv.Atoi(strings.TrimPrefix(page, "lane-"))
	return n, err == nil && strings.HasPrefix(page, "lane-") && n >= 0 && n < len(projectLanes)
}

func (v projectView) newProject(hero projectSection) []projectSection {
	hero.Title, hero.Description = "新建项目", "新建后你是项目负责人，可以加入成员、绑定 Gitea 仓库，再把工作拆成 Issue 派出去。"
	if v.project.ID == "" {
		hero.Title, hero.Description = "还没有项目", "新建一个项目，加入成员，再把工作拆成 Issue 派给成员的 bot。"
	} else {
		hero.Fields = []projectField{projectButton("issue.back", "返回看板", "")}
	}
	return []projectSection{hero, {Title: "项目名称", Place: "main", Fields: []projectField{
		{ID: "project_name", Type: "text", Label: "项目名称", Placeholder: "比如：官网改版"},
		projectButton("project.create", "新建项目", "primary"),
	}}, {Display: "list", Place: "aside", Title: "新建之后", Entries: []projectEntry{
		{Title: "加入成员", Text: "在「成员与设置」里按组织成员 ID 添加。", Tone: "running"},
		{Title: "绑定仓库", Text: "要派代码类工作时，绑定一个 Gitea 仓库。", Tone: "running"},
		{Title: "派出 Issue", Text: "每条 Issue 交给一名成员的 bot，交付后在这里评审。", Tone: "running"},
	}}}
}

// deliveryGuide explains the three kinds of delivery beside the form.
func deliveryGuide() projectSection {
	return projectSection{Display: "list", Place: "aside", Title: "交付方式", Entries: []projectEntry{
		{Title: "答复", Text: "bot 写一段回答，附上来源。适合调研、汇总和问答。"},
		{Title: "文件", Text: "bot 改项目工作区里的文件，评审时逐行看差异，批准后写回。"},
		{Title: "代码", Text: "bot 在绑定的 Gitea 仓库开 PR，在 Gitea 里评审和合并。需要先绑定仓库。"},
	}}
}

func (v projectView) settings(hero projectSection) []projectSection {
	hero.Title = "成员"
	hero.Description = "「" + v.project.Name + "」的成员和他们手上的工作。"
	if v.project.Role == "owner" {
		hero.Title = "成员与设置"
		hero.Description = "管理「" + v.project.Name + "」的成员、代码仓库和自动合并。"
	}
	hero.Fields = []projectField{projectButton("issue.back", "返回看板", "")}
	members := v.members()
	members.Place = "main"
	sections := []projectSection{hero, members}
	if v.project.Role == "owner" {
		sections = append(sections, v.projectManagement()...)
	}
	return sections
}

// notice puts the last action's result, or its error, under the hero.
func (v projectView) notice(hero *projectSection) {
	switch {
	case v.err != "":
		hero.Caption, hero.Tone = v.err, "danger"
	case v.status != "":
		hero.Caption, hero.Tone = v.status, "done"
	}
}

func (v projectView) projectFacts() ([]projectChip, string) {
	chips := []projectChip{{Label: "成员"}}
	if v.project.Role == "owner" {
		chips[0].Label = "我是负责人"
	}
	for _, r := range v.board.Repos {
		chips = append(chips, projectChip{Label: r.Repo})
	}
	if v.project.AutoMerge {
		chips = append(chips, projectChip{Label: "自动合并", Tone: "done"})
	}
	if len(v.board.Issues) == 0 {
		return chips, "本项目暂无 Issue。在下方新建一条，选好负责人和交付方式。"
	}
	open, review := 0, 0
	for _, issue := range v.board.Issues {
		if !issueFinished(issue) {
			open++
		}
		if issue.State == "review" {
			review++
		}
	}
	text := fmt.Sprintf("%d 条 Issue，%d 条还没结束", len(v.board.Issues), open)
	if review > 0 {
		text += fmt.Sprintf("，%d 条交付等评审", review)
	}
	return chips, text + "。" + v.loadLine()
}

// loadLine says who has how much in hand: 李雪 2 项在手，赵宇 1 项，王磊空闲。
func (v projectView) loadLine() string {
	counts := make(map[string]int, len(v.board.Load))
	for _, load := range v.board.Load {
		counts[load.UserID] = load.Count
	}
	var busy, idle []string
	for _, m := range v.board.Members {
		if n := counts[m.UserID]; n > 0 {
			busy = append(busy, fmt.Sprintf("%s %d 项", v.memberName(m.UserID), n))
		} else {
			idle = append(idle, v.memberName(m.UserID))
		}
	}
	var parts []string
	if len(busy) > 0 {
		parts = append(parts, "在手："+strings.Join(busy, "，"))
	}
	if len(idle) > 0 {
		parts = append(parts, "空闲："+strings.Join(idle, "、"))
	}
	if len(parts) == 0 {
		return ""
	}
	return "\n" + strings.Join(parts, "；") + "。"
}

// laneCap is how many cards a lane shows on the board; the rest are a click
// away on the lane's own page.
const laneCap = 6

// lanes are the board's columns, newest change first. all is a lane index to
// show whole on its own page, or -1 for the board.
func (v projectView) lanes(all int) projectSection {
	lanes := make([]projectLane, len(projectLanes))
	at := map[string]int{}
	for i, l := range projectLanes {
		lanes[i] = projectLane{Title: l.title, Tone: l.tone, Empty: l.empty, Items: []projectItem{}}
		for _, s := range l.states {
			at[s] = i
		}
	}
	issues := append([]cloister.Issue(nil), v.board.Issues...)
	sort.SliceStable(issues, func(a, b int) bool { return issues[a].UpdatedAt > issues[b].UpdatedAt })
	for _, issue := range issues {
		i, known := at[issue.State]
		item := projectItem{ID: "issue.open:" + issue.ID, Title: issue.Title, Person: v.memberName(issue.Assignee),
			Caption: optionLabel(deliveryKinds, issue.Kind), Note: v.trouble(issue)}
		if issue.Repo != "" {
			item.Caption = issue.Repo
		}
		if item.Person == "" && item.Note == "" {
			item.Note = "还没分派"
		}
		if issue.State == "blocked" {
			item.Tone = "danger"
		}
		if !known || issue.State != projectLanes[i].plain {
			item.Chips = []projectChip{stateChip(issue.State)}
		}
		lanes[i].Items = append(lanes[i].Items, item)
	}
	if all >= 0 {
		return projectSection{Display: "lanes", Lanes: lanes[all : all+1]}
	}
	for i := range lanes {
		if n := len(lanes[i].Items); n > laneCap {
			lanes[i].Count = &n
			lanes[i].Items = append(lanes[i].Items[:laneCap-1], projectItem{ID: fmt.Sprintf("project.page:lane-%d", i),
				Title: fmt.Sprintf("查看全部 %d 条", n), Caption: fmt.Sprintf("还有 %d 条没显示", n-laneCap+1)})
		}
	}
	return projectSection{Display: "lanes", Lanes: lanes}
}

func (v projectView) newIssue() (projectSection, bool) {
	if len(v.board.Members) == 0 {
		return projectSection{}, false
	}
	fields := []projectField{
		{ID: "title", Type: "text", Label: "标题", Placeholder: "一句话说清要做什么"},
		{ID: "body", Type: "textarea", Label: "说明", Placeholder: "背景、要求和验收标准"},
	}
	// A new Issue goes to its author by default, and to code into the
	// project's first repository when it has one.
	if people := v.memberOptions(); len(people) > 0 {
		label := "待分配（先听取总 Bot 建议）"
		if v.board.Assignable == nil {
			label = "选择成员"
		}
		var self any
		for i := range people {
			if people[i].Value == v.board.ViewerID {
				people[i].Label += "（我）"
				self = people[i].Value
			}
		}
		fields = append(fields, projectField{ID: "assignee", Type: "select", Label: "负责人", Value: self, Help: "默认派给自己。负责人的 Index 拟定方案，通过审核后开工。", Options: append([]projectOption{{"", label}}, people...)})
	}
	kinds, kind := deliveryKinds[:2], any(nil)
	if len(v.board.Repos) != 0 {
		kinds, kind = deliveryKinds, "code"
	}
	fields = append(fields, projectField{ID: "kind", Type: "select", Label: "交付方式", Value: kind, Options: kinds})
	if len(v.board.Repos) != 0 {
		repos := []projectOption{{"", "选择仓库（仅代码）"}}
		for _, r := range v.board.Repos {
			label := r.Repo
			if r.Reviewer != "" {
				label += "，评审人 " + r.Reviewer
			}
			repos = append(repos, projectOption{r.Repo, label})
		}
		fields = append(fields, projectField{ID: "repo", Type: "select", Label: "Gitea 仓库", Value: v.board.Repos[0].Repo, Options: repos})
	}
	fields = append(fields,
		projectField{ID: "review", Type: "toggle", Label: "交付后再评审", Value: v.board.Assignable == nil, Help: "开工前始终审核方案。关闭后答复和文件交付自动通过，代码仍需在 Gitea 评审。"},
		projectButton("issue.create:"+v.project.ID, "创建 Issue", "primary"))
	return projectSection{Title: "这项工作", Place: "main", Fields: fields}, true
}

func (v projectView) members() projectSection {
	counts := make(map[string]int, len(v.board.Load))
	for _, load := range v.board.Load {
		counts[load.UserID] = load.Count
	}
	entries := make([]projectEntry, 0, len(v.board.Members))
	for _, m := range v.board.Members {
		e := projectEntry{Title: v.memberName(m.UserID), Person: v.memberName(m.UserID), Caption: "成员"}
		if m.Role == "owner" {
			e.Caption = "管理员"
		}
		if m.DisplayName != "" && m.DisplayName != m.UserID {
			e.Caption += "，" + m.UserID
		}
		if n := counts[m.UserID]; n > 0 {
			e.Chips = []projectChip{{fmt.Sprintf("%d 项在手", n), "running"}}
		} else {
			e.Chips = []projectChip{{Label: "空闲"}}
		}
		entries = append(entries, e)
	}
	return projectSection{Display: "list", Place: "aside", Title: "成员", Caption: fmt.Sprintf("%d 人", len(entries)),
		Description: "项目还没有成员。", Entries: entries}
}

func (v projectView) projectManagement() []projectSection {
	id := v.project.ID
	membership := projectSection{Title: "成员与权限", Place: "main", Fields: []projectField{
		{ID: "user_id", Type: "text", Label: "组织成员 ID", Placeholder: "比如：zhangsan"},
		projectButton("project.member:"+id, "添加成员", ""),
	}}
	members := []projectOption{{"", "选择成员"}}
	owners := []projectOption{{"", "选择管理员"}}
	ownerCount := 0
	for _, member := range v.board.Members {
		if member.Role == "owner" {
			ownerCount++
			owners = append(owners, projectOption{member.UserID, memberLabel(member)})
		} else if member.Role == "member" {
			members = append(members, projectOption{member.UserID, memberLabel(member)})
		}
	}
	if len(members) > 1 {
		membership.Fields = append(membership.Fields,
			projectField{ID: "promote_user_id", Type: "select", Label: "设为管理员", Options: members},
			projectButton("project.member.promote:"+id, "设为管理员", ""))
	}
	if ownerCount > 1 && len(owners) > 1 {
		membership.Fields = append(membership.Fields,
			projectField{ID: "demote_user_id", Type: "select", Label: "取消管理员", Options: owners},
			projectButton("project.member.demote:"+id, "取消管理员", ""))
	}
	if len(members) > 1 {
		membership.Fields = append(membership.Fields,
			projectField{ID: "remove_user_id", Type: "select", Label: "移除成员", Options: members},
			projectButton("project.member.remove:"+id, "移除", "danger"))
	}
	repository := projectSection{Title: "绑定 Gitea 仓库", Place: "aside",
		Description: "绑定后可以新建代码类 Issue，交付以 PR 提交。", Fields: []projectField{
			{ID: "repo_owner", Type: "text", Label: "所有者"},
			{ID: "repo_name", Type: "text", Label: "仓库名称"},
			{ID: "repo_reviewer", Type: "text", Label: "评审人（可选）", Placeholder: "Gitea 用户名"},
			projectButton("project.repo:"+id, "绑定仓库", ""),
			projectButton("project.repoSetup:"+id, "创建私有仓库", "primary"),
		}}
	var bound []string
	for _, r := range v.board.Repos {
		if r.Reviewer != "" {
			bound = append(bound, r.Repo+"（评审人 "+r.Reviewer+"）")
		} else {
			bound = append(bound, r.Repo)
		}
	}
	if len(bound) > 0 {
		repository.Description = "已绑定：" + strings.Join(bound, "、") + "。再绑定一个仓库也可以。"
	}
	merge := projectSection{Title: "自动合并", Place: "aside", Fields: []projectField{
		{ID: "auto_merge", Type: "toggle", Label: "评审通过后自动合并", Value: v.project.AutoMerge,
			Help: "受组织策略与 Gitea 分支保护限制。"},
		projectButton("project.auto_merge:"+id, "保存", ""),
	}}
	return []projectSection{membership, repository, merge}
}

func (v projectView) memberOptions() []projectOption {
	fields := make([]projectOption, 0, len(v.board.Members))
	for _, m := range v.board.Members {
		if v.canAssign(m.UserID) {
			fields = append(fields, projectOption{m.UserID, memberLabel(m)})
		}
	}
	return fields
}

func (v projectView) canAssign(id string) bool {
	return v.board.Assignable == nil || slices.Contains(v.board.Assignable, id)
}

func (v projectView) memberName(id string) string {
	if id == "org:bot" {
		return "总 Bot"
	}
	for _, m := range v.board.Members {
		if id == m.UserID && m.DisplayName != "" {
			return m.DisplayName
		}
	}
	return id
}

// issueSections is one Issue's workflow: what it asks for, each round of
// delivery with its diff, the timeline, and on the side what can be done
// next.
func (v projectView) issueSections(issue cloister.Issue) []projectSection {
	chips := []projectChip{stateChip(issue.State), {Label: optionLabel(deliveryKinds, issue.Kind) + "交付"}}
	if issue.Review {
		chips = append(chips, projectChip{Label: "需要评审"})
	}
	if issue.Repo != "" {
		chips = append(chips, projectChip{Label: issue.Repo})
	}
	if issue.TicketID != "" {
		chips = append(chips, projectChip{Label: "Ticket " + issue.TicketID})
	}
	people := v.memberName(issue.Assignee) + " 负责，" + v.memberName(issue.Creator) + " 创建。"
	if issue.Assignee == "" {
		people = "还没分派，" + v.memberName(issue.Creator) + " 创建。"
	}
	hero := projectSection{Display: "hero", Title: issue.Title, Chips: chips,
		Description: strings.TrimSpace(people + "\n" + issue.Body),
		Fields:      []projectField{projectButton("issue.back", "返回看板", "")}}
	v.notice(&hero)
	sections := []projectSection{hero}
	if trouble := v.trouble(issue); trouble != "" {
		tone := "waiting"
		if issue.State == "blocked" {
			tone = "danger"
		}
		sections = append(sections, projectSection{Display: "list", Place: "main", Entries: []projectEntry{
			{Title: "需要处理", Text: trouble, Chips: []projectChip{{stateChip(issue.State).Label, tone}}},
		}})
	}
	var latest *cloister.Delivery
	rounds := 0
	for j := len(v.board.Deliveries) - 1; j >= 0; j-- {
		delivery := v.board.Deliveries[j]
		if delivery.IssueID != issue.ID {
			continue
		}
		rounds++
		sections = append(sections, deliverySection(delivery))
		if latest == nil || delivery.Round > latest.Round {
			latest = &delivery
		}
	}
	if rounds == 0 {
		sections = append(sections, projectSection{Place: "main", Title: "还没有交付",
			Description: "负责人提交交付后，每一轮都会出现在这里，评审意见跟在后面。"})
	}
	if v.diffID != "" {
		sections = append(sections, projectDiffSections(v.diff)...)
	}
	if t, ok := v.timeline(issue.ID); ok {
		sections = append(sections, t)
	}
	if latest != nil && reviewable(issue, *latest) {
		sections = append(sections, projectSection{Title: fmt.Sprintf("评审第 %d 轮", latest.Round), Place: "aside",
			Tone: "accent", Chips: []projectChip{{"等你评审", "accent"}}, Fields: []projectField{
				{ID: "review_text", Type: "textarea", Label: "评审意见", Placeholder: "要求修改时写清楚改哪里"},
				projectButton("issue.reject:"+latest.ID, "拒绝", "danger"),
				projectButton("issue.changes_requested:"+latest.ID, "要求修改", ""),
				projectButton("issue.approve:"+latest.ID, "批准", "primary"),
			}})
	}
	if issueFinished(issue) {
		return sections
	}
	sections = append(sections, projectSection{Title: "评论", Place: "aside", Fields: []projectField{
		{ID: "comment", Type: "textarea", Label: "评论内容", Placeholder: "补充要求或回答负责人的问题"},
		projectButton("issue.comment:"+issue.ID, "提交评论", ""),
	}})
	if issue.State == "awaiting" && issue.Assignee != "" && issue.Assignee == v.board.ViewerID {
		sections = append(sections, projectSection{Title: "方案审核", Place: "aside", Description: "在 Index 消息中通过方案或退回任务。提交修改意见后，旧方案失效，新方案仍需你审核。", Fields: []projectField{
			{ID: "plan_feedback", Type: "textarea", Label: "修改意见", Placeholder: "例如：补充空结果的验收用例"},
			projectButton("issue.revise:"+issue.ID, "让 Index 重拟方案", ""),
		}})
	}
	if options := v.memberOptions(); len(options) > 0 && (issue.Assignee == "" || v.canAssign(issue.Assignee)) {
		if issue.State == "proposed" {
			if issue.Parent == "" && issue.ProposedBy == "bot:"+issue.Creator && issue.Creator != v.board.ViewerID {
				sections = append(sections, projectSection{Title: "确认提议", Place: "aside", Description: "等提出需求的成员确认，确认前不会派发。"})
			} else {
				sections = append(sections, projectSection{Title: "确认提议", Place: "aside", Fields: []projectField{projectButton("issue.confirm:"+issue.ID, "确认提议并分派", "primary")}})
			}
		} else {
			label, hint := "改派", ""
			if issue.Assignee == "" {
				label = "分配"
				options = append([]projectOption{{"", "选择成员"}}, options...)
			} else if issue.State == "blocked" {
				label = "重试或改派"
				hint = "保留原负责人可重新派单，选择其他成员可改派。新方案仍需审核。"
			}
			sections = append(sections, projectSection{Title: label, Place: "aside", Description: hint, Fields: []projectField{
				{ID: "issue_assignee", Type: "select", Label: "负责人", Value: issue.Assignee, Options: options},
				projectButton("issue.assign:"+issue.ID, label, ""),
			}})
		}
	}
	return append(sections, projectSection{Title: "关闭 Issue", Place: "aside", Fields: []projectField{
		{ID: "close_reason", Type: "text", Label: "关闭原因", Placeholder: "比如：需求取消"},
		projectButton("issue.close:"+issue.ID, "关闭 Issue", "danger"),
	}})
}

func deliverySection(d cloister.Delivery) projectSection {
	ref := d.Reference
	state, ok := deliveryStates[d.State]
	if !ok {
		state = projectChip{Label: d.State}
	}
	s := projectSection{Place: "main", Chips: []projectChip{state},
		Title: fmt.Sprintf("第 %d 轮 %s交付", d.Round, optionLabel(deliveryKinds, d.Kind))}
	switch d.Kind {
	case "answer":
		s.Description = ref.Text
		if len(ref.Sources) != 0 {
			s.Description += "\n\n来源\n" + strings.Join(ref.Sources, "\n")
		}
	case "file":
		if ref.Note != "" {
			s.Description = ref.Note + "\n\n"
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
		s.Chips = append(s.Chips, projectChip{Label: "CI " + ci, Tone: ciTone(ci)})
		s.Description = fmt.Sprintf("%s 的 PR #%d，分支 %s。\n代码交付在 Gitea 的 PR 里评审。", ref.Repo, ref.PR, ref.Branch)
		if ref.URL != "" {
			s.Description += "\n" + ref.URL
			s.Fields = append(s.Fields, projectButton("issue.pr:"+d.ID, "在 Gitea 打开 PR", "primary"))
		}
	}
	return s
}

func ciTone(ci string) string {
	switch ci {
	case "success":
		return "done"
	case "failure", "error":
		return "danger"
	case "pending":
		return "running"
	}
	return ""
}

var eventLabels = map[string]string{
	"plan_revision": "要求重拟方案", "created": "新建", "proposed": "提议", "confirmed": "确认", "comment": "评论", "reassigned": "改派",
	"unassigned": "退回待分派", "approved": "批准", "changes_requested": "要求修改", "rejected": "拒绝",
	"withdrawn": "关闭", "merged": "采纳", "closed": "关闭", "ci": "CI 更新", "ci_failed": "CI 失败",
	"delivery": "交付", "assigned": "分派", "running": "开始执行", "waiting": "等人", "blocked": "受阻",
	// The same words as Cloister's own board (services/project/web/board.js); without them these showed as raw ids.
	"awaiting_start": "等待开工确认", "started": "开工", "executors": "执行者小结", "returned": "退回待分派", "unblocked": "解除阻塞",
	"dispatch_notified": "已通知接收端", "dispatch_deferred": "暂不开始", "dispatch_confirmed": "本人确认开始",
	"external_claimed": "接收端开始执行", "external_report": "接收端回报", "review_ready": "待评审", "ready_report": "交付说明",
	"bot_review": "评审 bot 要求修改", "bot_review_held": "评审 bot 意见（留给成员）", "bot_review_clear": "评审 bot 未发现问题",
}

var eventTones = map[string]string{
	"approved": "done", "merged": "done", "changes_requested": "waiting", "waiting": "waiting",
	"rejected": "danger", "ci_failed": "danger", "blocked": "danger", "withdrawn": "danger", "closed": "danger",
	"delivery": "accent", "running": "running", "assigned": "running", "confirmed": "running",
	"bot_review": "waiting", "bot_review_held": "waiting", "bot_review_clear": "done",
}

// eventDetail is what an Issue event's detail may say: a comment's text,
// a reason, the engine's report summary (blocked: what stopped the
// attempt), the new assignee.
type eventDetail struct {
	Text     string `json:"text"`
	Reason   string `json:"reason"`
	Summary  string `json:"summary"`
	Assignee string `json:"assignee"`
}

// trouble is what the Issue waits on someone to fix: Cloister's anomaly, or
// for a blocked Issue why it stopped, from the event that blocked it (the
// assignee's attempt reported blocked, with its reason).
func (v projectView) trouble(issue cloister.Issue) string {
	if issue.Anomaly != "" || issue.State != "blocked" {
		return issue.Anomaly
	}
	for j := len(v.board.Events) - 1; j >= 0; j-- {
		ev := v.board.Events[j]
		if ev.IssueID != issue.ID || ev.State != "blocked" {
			continue
		}
		var d eventDetail
		_ = json.Unmarshal(ev.Detail, &d)
		for _, why := range []string{d.Summary, d.Reason, d.Text} {
			if why != "" {
				return why
			}
		}
		return ""
	}
	return ""
}

func (v projectView) timeline(issueID string) (projectSection, bool) {
	var entries []projectEntry
	for j := len(v.board.Events) - 1; j >= 0; j-- {
		ev := v.board.Events[j]
		if ev.IssueID != issueID {
			continue
		}
		label := eventLabels[ev.Event]
		if label == "" {
			label = ev.Event
		}
		var details eventDetail
		_ = json.Unmarshal(ev.Detail, &details)
		var text []string
		if details.Assignee != "" {
			text = append(text, "交给 "+v.memberName(details.Assignee))
		}
		for _, detail := range []string{details.Text, details.Reason, details.Summary} {
			if detail != "" {
				text = append(text, detail)
			}
		}
		entry := projectEntry{Title: strings.TrimSpace(v.memberName(ev.Actor) + " " + label), Caption: ev.At,
			Text: strings.Join(text, "\n"), Tone: eventTones[ev.Event]}
		if ev.State != "" {
			chip := stateChip(ev.State)
			entry.Chips = []projectChip{{Label: chip.Label}}
		}
		entries = append(entries, entry)
	}
	if len(entries) == 0 {
		return projectSection{}, false
	}
	return projectSection{Display: "timeline", Place: "main", Title: "经过", Caption: fmt.Sprintf("%d 条记录", len(entries)), Entries: entries}, true
}

func projectDiffSections(diff cloister.ProjectDiff) []projectSection {
	description := fmt.Sprintf("基线版本 %d，%d 个文件有变化", diff.Parent, len(diff.Files))
	if diff.Revision != nil {
		description += fmt.Sprintf("，已写回版本 %d", *diff.Revision)
	}
	sections := []projectSection{{Place: "main", Title: "文件差异", Description: description + "。"}}
	changes := map[string]projectChip{"added": {"新增", "done"}, "modified": {"修改", "accent"}, "deleted": {"删除", "danger"}}
	for _, file := range diff.Files {
		section := projectSection{Display: "diff", Place: "main", Title: file.Path}
		if chip, ok := changes[file.Change]; ok {
			section.Chips = []projectChip{chip}
		}
		for _, line := range file.Lines {
			section.Lines = append(section.Lines, projectLine{Op: line.Op, Text: strings.TrimSuffix(line.Line, "\n")})
		}
		if file.Lines == nil && !quireProjectFile(file.Path) {
			section.Description = "二进制文件，下载后查看。"
		}
		if quireProjectFile(file.Path) && file.Before != nil && file.After != nil {
			section.Fields = append(section.Fields, projectButton("file.compare:"+file.Path, "并排预览", "primary"))
		}
		verb := "下载"
		if previewableProjectFile(file.Path) {
			verb = "预览"
		}
		if file.Before != nil {
			section.Fields = append(section.Fields, projectButton("file.before:"+file.Path, verb+"交付前", ""))
		}
		if file.After != nil {
			section.Fields = append(section.Fields, projectButton("file.after:"+file.Path, verb+"交付后", ""))
		}
		sections = append(sections, section)
	}
	return sections
}

package core

// Project tasks on this device (ADR 0008). When the member's bot picks a
// local executor for a code Issue, the engine's task.launch carries the
// Issue (`project`) and comes here over the org link instead of going to
// Cloister's cloud dispatch. The task runs in the repository workspace the
// member mapped to that Issue's repo — a clone of it, attached to this
// plugin so its model calls go through the org gateway — in a worktree on
// the local branch alcove/<branch>. After each turn the worktree is
// committed and pushed with the member's own git credentials (Cloister
// holds no Gitea write credential), and the pull request is opened with the
// member's Gitea credential, the member its author (forgepull.go), or the
// one open on the branch kept; Cloister records the delivery from the PR
// webhook. When it cannot be opened, the panel says why and keeps 开 PR on
// the compare page.
// Events for the engine go to daily (org.project.local_events) and are kept
// until daily took them.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strings"
	"time"

	"github.com/yiyiSmallti/precinct-dovetail/plugins/alcove/cloister/internal/cloister"
	alcove "github.com/yiyiSmallti/precinct-dovetail/sdk/alcove-plugin-go"
)

// cloudSandbox is the executor id of Cloister's cloud dispatch.
const cloudSandbox = "cloud-sandbox"

// deliverPrefix marks a project task's delivery row on the task panel.
const deliverPrefix = "deliver:"

// RepoWS is a clone of a project repository attached to this plugin as the
// place its code Issues run on this device. It is not synced with Cloister:
// the repository is the source of truth.
type RepoWS struct {
	AlcoveID string `json:"alcove_id"`
	Repo     string `json:"repo"`
	Name     string `json:"name"`
	Dir      string `json:"dir"`
}

// ProjectLocal is one device-run project task, by the engine's task id.
type ProjectLocal struct {
	TaskID     string `json:"task_id"`
	TicketID   string `json:"ticket_id"`
	Title      string `json:"title"`
	Prompt     string `json:"prompt"`
	Executor   string `json:"executor"`
	ProjectID  string `json:"project_id"`
	IssueID    string `json:"issue_id"`
	Generation int    `json:"generation"`
	Repo       string `json:"repo"`
	Workspace  string `json:"workspace"`
	Session    string `json:"session,omitempty"`
	Worktree   string `json:"worktree,omitempty"`
	// State: starting | running | pushing | pushed | push_failed | stopped | failed.
	State string `json:"state"`
	Turns int    `json:"turns,omitempty"`
	// Report is the last turn's answer, held while its push is pending.
	Report  string `json:"report,omitempty"`
	PushErr string `json:"push_err,omitempty"`
	// CompareURL opens the PR form for the pushed branch.
	CompareURL string `json:"compare_url,omitempty"`
	// PRURL and PRNumber are the branch's pull request, opened as the
	// member or found open; PRErr is why none could be, after the push.
	PRURL    string   `json:"pr_url,omitempty"`
	PRNumber int      `json:"pr_number,omitempty"`
	PRErr    string   `json:"pr_err,omitempty"`
	Inputs   []string `json:"inputs,omitempty"`
	// Kind "file": a file Issue run in Dir, a copy of the project
	// workspace's revision Base (BaseFiles, once Pulled); a delivery is
	// the proposal Proposal of Paths (filelocal.go).
	Kind      string               `json:"kind,omitempty"`
	Dir       string               `json:"dir,omitempty"`
	Pulled    bool                 `json:"pulled,omitempty"`
	Base      int                  `json:"base,omitempty"`
	BaseFiles map[string]FileState `json:"base_files,omitempty"`
	Proposal  string               `json:"proposal,omitempty"`
	Paths     []string             `json:"paths,omitempty"`
	// LayerCommit is the session layer's commit the delivery was taken
	// from (ADR 0015 决定 7), when the task ran in one.
	LayerCommit string `json:"layer_commit,omitempty"`
	// CarriedFrom is the earlier task of the same Issue whose session layer
	// this one was asked to go on from (task.start layerFrom).
	CarriedFrom string `json:"carried_from,omitempty"`
}

// carriedLocked is the last delivery of t's Issue in t's file workspace
// taken from a session layer: the redo goes on from it. A delivery counts
// by its record (proposal and layer commit), also once its task was stopped
// afterwards.
func (c *Core) carriedLocked(t *ProjectLocal) *ProjectLocal {
	var best *ProjectLocal
	for _, x := range c.st.ProjectLocal {
		if x == t || x.IssueID != t.IssueID || x.Workspace != t.Workspace || x.Kind != "file" || x.Proposal == "" || x.LayerCommit == "" {
			continue
		}
		if best == nil || x.Generation > best.Generation || x.Generation == best.Generation && x.TaskID > best.TaskID {
			best = x
		}
	}
	return best
}

// ProjectLocalEvent is a task.update for the engine not yet taken by daily.
type ProjectLocalEvent struct {
	TaskID   string         `json:"taskId"`
	TicketID string         `json:"ticketId"`
	Event    map[string]any `json:"event"`
}

type projectLaunch struct {
	TaskID   string `json:"taskId"`
	TicketID string `json:"ticketId"`
	Title    string `json:"title"`
	Prompt   string `json:"prompt"`
	Executor string `json:"executor"`
	Worktree *struct {
		Name string `json:"name"`
	} `json:"worktree"`
	Project *struct {
		ProjectID   string `json:"projectId"`
		IssueID     string `json:"issueId"`
		Generation  int    `json:"generation"`
		Deliverable string `json:"deliverable"`
	} `json:"project"`
}

// issueBranch is Cloister's branch name for an Issue's dispatch generation;
// the server's answer (GET …/branch) is authoritative at push time.
func issueBranch(issue string, generation int) string {
	if generation <= 1 {
		return "issue-" + issue
	}
	return fmt.Sprintf("issue-%s-g%d", issue, generation)
}

// projectLocal handles the org link's project task calls that belong to a
// device-run task; handled false sends the call on to Cloister.
func (c *Core) projectLocal(ctx context.Context, operation string, raw json.RawMessage) (bool, json.RawMessage, error) {
	switch operation {
	case "launch":
		var q projectLaunch
		if json.Unmarshal(raw, &q) != nil || q.Project == nil || q.Executor == "" || q.Executor == cloudSandbox {
			return false, nil, nil
		}
		res, err := c.launchProjectLocal(ctx, q)
		if err != nil {
			return true, nil, err
		}
		b, _ := json.Marshal(res)
		return true, b, nil
	case "resolve":
		// The daily plugin runs the Issue as a card of the coding bot's
		// organisation instance (ADR 0011 C5): it needs the repository and
		// the workspace here holding a clone of it.
		var q struct {
			ProjectID string `json:"projectId"`
			IssueID   string `json:"issueId"`
		}
		if json.Unmarshal(raw, &q) != nil || q.ProjectID == "" || q.IssueID == "" {
			return true, nil, errors.New("resolve needs projectId and issueId")
		}
		res, err := c.resolveRepo(ctx, q.ProjectID, q.IssueID)
		if err != nil {
			return true, nil, err
		}
		b, _ := json.Marshal(res)
		return true, b, nil
	case "input", "stop":
		var q struct {
			TaskID  string `json:"taskId"`
			InputID string `json:"inputId"`
			Text    string `json:"text"`
		}
		json.Unmarshal(raw, &q)
		c.mu.Lock()
		t := c.st.ProjectLocal[q.TaskID]
		c.mu.Unlock()
		if t == nil {
			return false, nil, nil
		}
		var res any
		var err error
		if operation == "input" {
			res, err = c.projectLocalInput(ctx, q.TaskID, q.InputID, q.Text)
		} else {
			res, err = c.projectLocalStop(ctx, q.TaskID)
		}
		if err != nil {
			return true, nil, err
		}
		b, _ := json.Marshal(res)
		return true, b, nil
	}
	return false, nil, nil
}

type launchAnswer struct {
	Accepted bool   `json:"accepted"`
	Reason   string `json:"reason,omitempty"`
}

func (c *Core) launchProjectLocal(ctx context.Context, q projectLaunch) (launchAnswer, error) {
	if q.TaskID == "" || q.TicketID == "" || q.Project.ProjectID == "" || q.Project.IssueID == "" {
		return launchAnswer{Reason: "task.launch needs taskId, ticketId and the project Issue"}, nil
	}
	c.mu.Lock()
	if c.st.ProjectLocal[q.TaskID] != nil {
		c.mu.Unlock()
		return launchAnswer{Accepted: true}, nil
	}
	c.mu.Unlock()
	if q.Project.Deliverable == "file" {
		return c.launchProjectFile(q), nil
	}
	if q.Project.Deliverable != "code" {
		return launchAnswer{Reason: "这类 Issue 不支持本机执行者，请改派云沙盒"}, nil
	}
	repo, err := c.issueRepo(ctx, q.Project.ProjectID, q.Project.IssueID)
	if err != nil {
		return launchAnswer{}, err
	}
	if repo == "" {
		return launchAnswer{Reason: "这个 Issue 没有绑定代码仓库"}, nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	ws := c.repoWorkspaceLocked(repo)
	if ws == nil {
		if c.st.WantedRepos == nil {
			c.st.WantedRepos = map[string]bool{}
		}
		c.st.WantedRepos[repo] = true
		c.save()
		c.spawn(func() { c.refreshUI() })
		return launchAnswer{Reason: fmt.Sprintf("仓库 %s 还没有对应本机的工作区：请在连廊设置的「组织工作区」里把它的一份 clone 设为这个仓库的代码工作区", repo)}, nil
	}
	if c.st.ProjectLocal == nil {
		c.st.ProjectLocal = map[string]*ProjectLocal{}
	}
	t := &ProjectLocal{TaskID: q.TaskID, TicketID: q.TicketID, Title: q.Title, Prompt: q.Prompt, Executor: q.Executor,
		ProjectID: q.Project.ProjectID, IssueID: q.Project.IssueID, Generation: q.Project.Generation, Repo: repo,
		Workspace: ws.AlcoveID, State: "starting"}
	c.st.ProjectLocal[q.TaskID] = t
	if err := c.save(); err != nil {
		delete(c.st.ProjectLocal, q.TaskID)
		return launchAnswer{Reason: "the plugin could not store the task"}, nil
	}
	c.spawn(func() { c.startProjectLocal(q.TaskID) })
	return launchAnswer{Accepted: true}, nil
}

type resolveAnswer struct {
	Repo        string `json:"repo,omitempty"`
	WorkspaceID string `json:"workspaceId,omitempty"`
	Reason      string `json:"reason,omitempty"`
}

// resolveRepo is the Issue's repository and the workspace here it runs in;
// without one, the settings ask for it as for a local executor's launch.
func (c *Core) resolveRepo(ctx context.Context, project, issue string) (resolveAnswer, error) {
	repo, err := c.issueRepo(ctx, project, issue)
	if err != nil {
		return resolveAnswer{}, err
	}
	if repo == "" {
		return resolveAnswer{Reason: "这个 Issue 没有绑定代码仓库"}, nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	ws := c.repoWorkspaceLocked(repo)
	if ws == nil {
		if c.st.WantedRepos == nil {
			c.st.WantedRepos = map[string]bool{}
		}
		c.st.WantedRepos[repo] = true
		c.save()
		c.spawn(func() { c.refreshUI() })
		return resolveAnswer{Repo: repo, Reason: fmt.Sprintf("仓库 %s 还没有对应本机的工作区：请在连廊设置的「组织工作区」里把它的一份 clone 设为这个仓库的代码工作区", repo)}, nil
	}
	return resolveAnswer{Repo: repo, WorkspaceID: ws.AlcoveID}, nil
}

// issueRepo is the repository the Issue is bound to, from the project board.
func (c *Core) issueRepo(ctx context.Context, project, issue string) (string, error) {
	var board cloister.ProjectBoard
	err := c.call(ctx, func(token string) (err error) {
		board, err = c.client().ProjectBoard(ctx, token, project)
		return err
	})
	if err != nil {
		return "", err
	}
	for _, i := range board.Issues {
		if i.ID == issue {
			return i.Repo, nil
		}
	}
	return "", fmt.Errorf("issue %s is not on project %s's board", issue, project)
}

func (c *Core) repoWorkspaceLocked(repo string) *RepoWS {
	for _, w := range c.st.RepoWorkspaces {
		if w.Repo == repo {
			return w
		}
	}
	return nil
}

// startProjectLocal starts the task in its repository workspace: this plugin
// owns the workspace, so Alcove asks nobody.
func (c *Core) startProjectLocal(id string) {
	c.mu.Lock()
	t := c.st.ProjectLocal[id]
	if t == nil || t.State != "starting" {
		c.mu.Unlock()
		return
	}
	if t.Kind == "file" && !t.Pulled {
		project, dir := t.ProjectID, t.Dir
		c.mu.Unlock()
		ctx, cancel := context.WithTimeout(c.life(), 10*time.Minute)
		base, files, err := c.pullProjectFiles(ctx, project, dir)
		cancel()
		c.mu.Lock()
		if t.State != "starting" || c.life().Err() != nil {
			c.mu.Unlock()
			return
		}
		if err != nil {
			c.launchFailedLocked(t, "没能把项目工作区拉到本机："+err.Error())
			c.save()
			c.mu.Unlock()
			return
		}
		t.Base, t.BaseFiles, t.Pulled = base, files, true
		c.save()
	}
	req := alcove.TaskRequest{ID: id, Title: t.Title, Prompt: t.Prompt, Origin: "daily", Executor: t.Executor, WorkspaceID: t.Workspace}
	if t.Kind != "file" {
		branch := issueBranch(t.IssueID, t.Generation)
		req.Worktree, req.Branch = branch, branch
	} else if prev := c.carriedLocked(t); prev != nil {
		// A redo of a delivered Issue (back in progress after review or an
		// approved conflict): its layer goes on from the last delivery's,
		// with the base pulled just now brought in (ADR 0015 决定 7).
		req.LayerFrom = prev.TaskID
		t.CarriedFrom = prev.TaskID
		c.save()
	}
	c.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	res, err := c.h.TaskStart(ctx, req)
	cancel()
	c.mu.Lock()
	defer c.mu.Unlock()
	if t.State != "starting" {
		// Stopped while Alcove was starting it: the session it started anyway is cancelled.
		if err == nil && res.Accepted && res.SessionID != "" {
			t.Session, t.Worktree = res.SessionID, res.WorktreePath
			c.save()
			c.spawn(func() { c.cancelProjectSession(t.Workspace, res.SessionID) })
		}
		return
	}
	switch {
	case err != nil:
		c.launchFailedLocked(t, "Alcove 没能在本机拉起执行者："+err.Error())
	case !res.Accepted:
		c.launchFailedLocked(t, "Alcove 没有拉起执行者："+res.Reason)
	default:
		t.State, t.Session, t.Worktree = "running", res.SessionID, res.WorktreePath
		c.queueProjectEventLocked(t, "started", map[string]any{"kind": "started", "sessionRef": res.SessionID})
		if ev, ok := c.projectIdle[t.Workspace+"|"+res.SessionID]; ok {
			c.projectIdleLocked(t, ev)
		}
	}
	if !c.projectStartingLocked(t.Workspace) {
		for k := range c.projectIdle {
			if strings.HasPrefix(k, t.Workspace+"|") {
				delete(c.projectIdle, k)
			}
		}
	}
	c.save()
}

// launchFailedLocked ends a start that never got going (Alcove refused it,
// its git fetch had no credential, the project files did not come down):
// the attempt is failed here, and the engine hears its Ticket is blocked on
// the person, with the reason. A failed report would hand the Issue back
// unassigned (Cloister SPEC 3.7); blocked keeps it with the member, who
// fixes what the reason says and retries from the board.
func (c *Core) launchFailedLocked(t *ProjectLocal, reason string) {
	t.State = "failed"
	c.queueProjectEventLocked(t, "failed", map[string]any{"kind": "report", "text": withoutUserinfo(reason), "final": false, "state": "blocked"})
}

func (c *Core) projectStartingLocked(ws string) bool {
	for _, x := range c.st.ProjectLocal {
		if x.State == "starting" && x.Workspace == ws {
			return true
		}
	}
	return false
}

func (c *Core) cancelProjectSession(ws, session string) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if _, err := c.h.SessionCancel(ctx, ws, session); err != nil {
		c.logf("debug", "project local cancel %s: %v", session, err)
	}
}

// queueProjectEventLocked keeps an event for daily and sends it soon.
func (c *Core) queueProjectEventLocked(t *ProjectLocal, suffix string, ev map[string]any) {
	ev["id"] = t.TaskID + ":" + suffix
	c.st.ProjectEvents = append(c.st.ProjectEvents, ProjectLocalEvent{TaskID: t.TaskID, TicketID: t.TicketID, Event: ev})
	c.spawn(func() { c.flushProjectEvents(context.Background()) })
}

// flushProjectEvents hands the waiting events to daily; those it took are
// dropped, the rest go with the next try.
func (c *Core) flushProjectEvents(ctx context.Context) {
	c.projectEvMu.Lock()
	defer c.projectEvMu.Unlock()
	c.mu.Lock()
	events := append([]ProjectLocalEvent(nil), c.st.ProjectEvents...)
	c.mu.Unlock()
	if len(events) == 0 || !c.link.IsConnected() {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := c.link.DeliverProjectLocalEvents(ctx, events); err != nil {
		c.logf("debug", "project local events: %v", err)
		return
	}
	c.mu.Lock()
	c.st.ProjectEvents = c.st.ProjectEvents[min(len(events), len(c.st.ProjectEvents)):]
	c.save()
	c.mu.Unlock()
}

func (c *Core) projectLocalInput(ctx context.Context, id, inputID, text string) (any, error) {
	c.mu.Lock()
	t := c.st.ProjectLocal[id]
	if t == nil || t.Session == "" || t.State == "stopped" || t.State == "failed" {
		c.mu.Unlock()
		return map[string]bool{"delivered": false}, nil
	}
	for _, in := range t.Inputs {
		if in == inputID {
			c.mu.Unlock()
			return map[string]bool{"delivered": true}, nil
		}
	}
	// Running before the prompt goes, so a turn end that comes back first is taken.
	ws, session, prev := t.Workspace, t.Session, t.State
	t.State = "running"
	c.mu.Unlock()
	if _, err := c.h.SessionPrompt(ctx, ws, session, text); err != nil {
		c.mu.Lock()
		if t.State == "running" {
			t.State = prev
		}
		c.mu.Unlock()
		return nil, err
	}
	c.mu.Lock()
	if inputID != "" {
		t.Inputs = append(t.Inputs, inputID)
	}
	c.save()
	c.mu.Unlock()
	return map[string]bool{"delivered": true}, nil
}

func (c *Core) projectLocalStop(ctx context.Context, id string) (any, error) {
	c.mu.Lock()
	t := c.st.ProjectLocal[id]
	if t == nil {
		c.mu.Unlock()
		return map[string]bool{"ok": true}, nil
	}
	ws, session := t.Workspace, t.Session
	t.State = "stopped"
	if cancel := c.projectPush[id]; cancel != nil {
		cancel()
	}
	c.save()
	c.mu.Unlock()
	if session != "" {
		if _, err := c.h.SessionCancel(ctx, ws, session); err != nil {
			return nil, err
		}
	}
	c.removeDeliverRow(id)
	return map[string]bool{"ok": true}, nil
}

// projectSessionIdle is the end of a device-run project task's turn; false
// when the session is not one.
func (c *Core) projectSessionIdle(ev alcove.SessionIdle) bool {
	c.mu.Lock()
	var t *ProjectLocal
	for _, x := range c.st.ProjectLocal {
		if x.Session == ev.SessionID && x.Workspace == ev.WorkspaceID {
			t = x
		}
	}
	if t == nil {
		// The turn may end before Alcove answers the task's start.
		if c.projectStartingLocked(ev.WorkspaceID) {
			if c.projectIdle == nil {
				c.projectIdle = map[string]alcove.SessionIdle{}
			}
			c.projectIdle[ev.WorkspaceID+"|"+ev.SessionID] = ev
		}
		c.mu.Unlock()
		return false
	}
	defer c.mu.Unlock()
	c.projectIdleLocked(t, ev)
	return true
}

func (c *Core) projectIdleLocked(t *ProjectLocal, ev alcove.SessionIdle) {
	delete(c.projectIdle, ev.WorkspaceID+"|"+ev.SessionID)
	if t.State != "running" {
		return
	}
	t.Turns++
	if ev.Error != "" {
		t.State = "failed"
		c.queueProjectEventLocked(t, fmt.Sprintf("failed%d", t.Turns), map[string]any{"kind": "failed", "reason": clip(ev.Error, 1900)})
		c.save()
		return
	}
	t.State, t.Report = "pushing", ev.Text
	if strings.TrimSpace(t.Report) == "" {
		t.Report = "（任务没有给出文字汇报）"
	}
	c.save()
	c.spawn(func() { c.pushProjectLocal(t.TaskID) })
}

// pushProjectLocal commits what the executor left in the worktree and pushes
// the branch Cloister names, with the member's own git credentials; then the
// turn's report goes to the engine with the code deliverable.
func (c *Core) pushProjectLocal(id string) {
	c.mu.Lock()
	t := c.st.ProjectLocal[id]
	if t == nil || (t.State != "pushing" && t.State != "push_failed") {
		c.mu.Unlock()
		return
	}
	t.State = "pushing"
	if t.Kind == "file" {
		c.mu.Unlock()
		c.submitProjectFile(id)
		return
	}
	project, issue, generation, dir, title, report, ws := t.ProjectID, t.IssueID, t.Generation, t.Worktree, t.Title, t.Report, t.Workspace
	// A stop cancels the push.
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	if c.projectPush == nil {
		c.projectPush = map[string]context.CancelFunc{}
	}
	c.projectPush[id] = cancel
	c.mu.Unlock()
	var target struct {
		Branch string `json:"branch"`
		Base   string `json:"base"`
		Repo   struct {
			Owner    string `json:"owner"`
			Name     string `json:"name"`
			CloneURL string `json:"clone_url"`
			WebURL   string `json:"web_url"`
		} `json:"repo"`
	}
	err := c.call(ctx, func(token string) error {
		return c.client().ProjectMutation(ctx, token, "GET", nil, &target, project, "issues", issue, "branch")
	})
	if err == nil && (target.Branch == "" || target.Repo.CloneURL == "") {
		err = errors.New("连廊没有给出推送的分支或仓库地址")
	}
	if err == nil {
		err = commitAndPush(ctx, dir, title, target.Repo.CloneURL, target.Branch, c.forgeGitEnv(ctx, target.Repo.CloneURL)...)
	}
	// The pull request, as the member: a later turn's push finds it open.
	var pr pullRef
	var prErr error
	if err == nil {
		issueTitle := c.issueTitle(ctx, project, issue, title)
		var clone string
		c.mu.Lock()
		if w := c.st.RepoWorkspaces[ws]; w != nil {
			clone = w.Dir
		}
		c.mu.Unlock()
		pr, prErr = c.openPull(ctx, pullTarget{Owner: target.Repo.Owner, Name: target.Repo.Name, WebURL: target.Repo.WebURL, Head: target.Branch, Base: target.Base,
			Title: issueTitle, Body: c.pullBody(issueTitle, issue, generation, target.Branch, report, dir, clone)})
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.projectPush, id)
	if t.State != "pushing" {
		return
	}
	if err != nil {
		t.State, t.PushErr = "push_failed", err.Error()
		c.save()
		c.spawn(func() { c.upsertDeliverRow(id) })
		return
	}
	t.State, t.PushErr = "pushed", ""
	t.CompareURL = compareURL(target.Repo.WebURL, target.Base, target.Branch)
	text := t.Report
	deliverable := map[string]any{"kind": "code", "repo": target.Repo.Owner + "/" + target.Repo.Name, "branch": target.Branch, "url": t.CompareURL}
	switch {
	case prErr == nil:
		t.PRURL, t.PRNumber, t.PRErr = pr.URL, pr.Number, ""
	case t.PRURL != "":
		// An earlier turn's pull request stays the delivery; the push went to its branch.
		t.PRErr = prErr.Error()
		text += "\n\n（修正已推到 " + target.Branch + "，PR 跟着更新；这次没能核对 PR：" + t.PRErr + "）"
	default:
		// The person is told why, with where to open it by hand; the push stands.
		t.PRErr = prErr.Error()
		text += "\n\n（分支已推到 " + target.Branch + "，没能用成员的 Gitea 账号开 PR：" + t.PRErr + "。可以在 compare 页手动开：" + t.CompareURL + "）"
	}
	if prErr != nil {
		c.logf("warn", "Issue %s: %s is pushed, no pull request: %s", issue, target.Branch, t.PRErr)
	}
	if t.PRURL != "" {
		deliverable["url"], deliverable["pr"] = t.PRURL, t.PRNumber
	}
	c.queueProjectEventLocked(t, fmt.Sprintf("r%d", t.Turns), map[string]any{"kind": "report", "text": text, "final": true, "state": "ready",
		"deliverable": deliverable})
	t.Report = ""
	c.save()
	c.spawn(func() { c.upsertDeliverRow(id) })
}

// commitAndPush commits the worktree's changes, if any, and pushes HEAD to
// branch at remote. Git runs with the member's own environment and
// credential helpers; it never prompts.
func commitAndPush(ctx context.Context, dir, title, remote, branch string, env ...string) error {
	if dir == "" {
		return errors.New("这个任务没有 worktree，不能推送")
	}
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		return fmt.Errorf("任务的 worktree 文件夹已不存在：%s", dir)
	}
	git := func(args ...string) (string, error) {
		cmd := exec.CommandContext(ctx, "git", args...)
		cmd.Dir = dir
		cmd.Env = append(append(os.Environ(), "GIT_TERMINAL_PROMPT=0"), env...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			return "", fmt.Errorf("git %s：%s", args[0], withoutUserinfo(strings.TrimSpace(string(out))))
		}
		return strings.TrimSpace(string(out)), nil
	}
	status, err := git("status", "--porcelain")
	if err != nil {
		return err
	}
	if status != "" {
		if _, err := git("add", "-A"); err != nil {
			return err
		}
		args := []string{"commit", "-m", title}
		if email, _ := git("config", "user.email"); email == "" {
			args = append([]string{"-c", "user.name=Alcove", "-c", "user.email=alcove@localhost"}, args...)
		}
		if _, err := git(args...); err != nil {
			return err
		}
	}
	_, err = git("push", remote, "HEAD:refs/heads/"+branch)
	return err
}

// upsertDeliverRow shows the task's delivery on the panel: a failed push
// with 重试推送, the pull request opened with 打开 PR, or, when it could
// not be opened, why, with 开 PR on the compare page.
func (c *Core) upsertDeliverRow(id string) {
	if !c.cfg.Panel {
		return
	}
	c.mu.Lock()
	t := c.st.ProjectLocal[id]
	if t == nil {
		c.mu.Unlock()
		return
	}
	row := alcove.PanelTask{ID: deliverPrefix + id, Origin: "cloister", WorkspaceID: t.Workspace, Executor: t.Executor,
		Issue: &alcove.IssueRef{ID: t.IssueID, Title: t.Title}}
	switch {
	case t.Kind == "file":
		if !fileDeliverRow(t, &row) {
			c.mu.Unlock()
			return
		}
	case t.State == "push_failed":
		row.Title, row.State = "推送没有成功："+t.Title, "waiting"
		row.Detail = "推送用的是你本机的 git 凭据。\n\n" + t.PushErr
		row.Actions = []alcove.PanelAction{{ID: "retry_push", Label: "重试推送", Style: "primary"}}
	case t.State == "pushed" && t.PRURL != "":
		row.Title, row.State = "已开 PR："+t.Title, "done"
		row.Detail = fmt.Sprintf("分支已推到 %s，已用你的 Gitea 账号开 PR #%d：%s\n连廊按分支认领成这个 Issue 的交付，评审意见会作为新的输入回来。", t.Repo, t.PRNumber, t.PRURL)
		row.Deliverable = &alcove.PanelDeliverable{Kind: "pr", Summary: fmt.Sprintf("%s #%d", t.Repo, t.PRNumber), URL: t.PRURL}
		row.Actions = []alcove.PanelAction{{ID: "open_pr", Label: "打开 PR"}}
	case t.State == "pushed":
		row.Title, row.State = "已推送，没能开 PR："+t.Title, "waiting"
		row.Detail = "分支已推到 " + t.Repo + "，用你的 Gitea 账号开 PR 没有成功：" + t.PRErr + "\n\n点「开 PR」在 compare 页手动开；开了之后连廊按分支认领、进评审。"
		row.Deliverable = &alcove.PanelDeliverable{Kind: "pr", Summary: "分支 " + issueBranch(t.IssueID, t.Generation), URL: t.CompareURL}
		row.Actions = []alcove.PanelAction{{ID: "open_pr", Label: "开 PR", Style: "primary"}}
	default:
		c.mu.Unlock()
		return
	}
	c.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := c.h.UpsertTask(ctx, row); err != nil {
		c.logf("warn", "delivery panel row %s: %v", id, err)
	}
}

func (c *Core) removeDeliverRow(id string) {
	if !c.cfg.Panel {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := c.h.RemoveTask(ctx, deliverPrefix+id); err != nil {
		c.logf("debug", "delivery panel row %s: remove: %v", id, err)
	}
}

// deliverAction is a button on a delivery row.
func (c *Core) deliverAction(id, action string) (bool, string) {
	c.mu.Lock()
	t := c.st.ProjectLocal[id]
	if t == nil {
		c.mu.Unlock()
		return false, "这个任务已经不在了"
	}
	state, compare, file := t.State, t.CompareURL, t.Kind == "file"
	if t.PRURL != "" {
		compare = t.PRURL
	}
	c.mu.Unlock()
	switch action {
	case "retry_push", "retry_submit":
		if state != "push_failed" || file != (action == "retry_submit") {
			return false, "现在没有要重试的推送"
		}
		c.spawn(func() { c.pushProjectLocal(id) })
		return true, ""
	case "open_pr":
		if compare == "" || c.cfg.OpenURL == nil {
			return false, "打不开 PR 页面：" + compare
		}
		if err := c.cfg.OpenURL(compare); err != nil {
			return false, err.Error()
		}
		return true, ""
	}
	return false, "unknown action " + action
}

// resumeProjectLocal picks up after a restart: starts left unanswered are
// asked again, pushes left half done are tried again.
func (c *Core) resumeProjectLocal() {
	c.mu.Lock()
	var start, push, rows []string
	for id, t := range c.st.ProjectLocal {
		rows = append(rows, id)
		switch t.State {
		case "starting":
			start = append(start, id)
		case "pushing":
			push = append(push, id)
		}
	}
	c.mu.Unlock()
	for _, id := range start {
		c.spawn(func() { c.startProjectLocal(id) })
	}
	for _, id := range push {
		c.spawn(func() { c.pushProjectLocal(id) })
	}
	for _, id := range rows {
		c.spawn(func() { c.upsertDeliverRow(id) })
	}
}

// repoLaunchHook answers Alcove before a runtime starts in a repository
// workspace: the org gateway on the member's bot grant. Nothing of it is
// synced, so there is no lease and no read-only period.
func (c *Core) repoLaunchHook(ctx context.Context) (map[string]string, *alcove.LaunchProvider) {
	c.mu.Lock()
	env := map[string]string{EnvOwner: "org:" + c.st.OrgID, EnvDataClass: "internal", EnvCloister: c.st.Server}
	c.mu.Unlock()
	return c.botRoute(ctx, env, "a repository workspace")
}

// markRepo makes a clone of repo the place its code Issues run here: the
// folder must be a git repository whose remotes include repo. Attached to
// this plugin, its runtimes go through the org gateway.
func (c *Core) markRepo(ctx context.Context, ws alcove.Workspace, repo string) error {
	if err := safeDir(ws.Dir); err != nil {
		return err
	}
	out, err := exec.CommandContext(ctx, "git", "-C", ws.Dir, "remote", "-v").Output()
	if err != nil {
		return fmt.Errorf("「%s」不是 git 仓库", ws.Name)
	}
	if !remotesInclude(string(out), repo) {
		return fmt.Errorf("「%s」的 git remote 里没有仓库 %s，请选它的 clone", ws.Name, repo)
	}
	c.mu.Lock()
	taken := c.repoWorkspaceLocked(repo) != nil
	c.mu.Unlock()
	if taken {
		return fmt.Errorf("仓库 %s 已经有代码工作区了", repo)
	}
	if err := c.h.WorkspaceAttach(ctx, ws.ID); err != nil {
		return fmt.Errorf("让 Alcove 把工作区交给组织网关：%w", err)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.st.RepoWorkspaces == nil {
		c.st.RepoWorkspaces = map[string]*RepoWS{}
	}
	c.st.RepoWorkspaces[ws.ID] = &RepoWS{AlcoveID: ws.ID, Repo: repo, Name: ws.Name, Dir: ws.Dir}
	delete(c.st.WantedRepos, repo)
	return c.save()
}

// wantedReposLocked are the repositories a launch asked for a code
// workspace of that has none yet, sorted; the caller holds mu.
func (c *Core) wantedReposLocked() []string {
	var repos []string
	for repo := range c.st.WantedRepos {
		if c.repoWorkspaceLocked(repo) == nil {
			repos = append(repos, repo)
		}
	}
	sort.Strings(repos)
	return repos
}

// readRemotes reads `git remote -v` of the personal workspaces' folders on
// each page refresh while a repository waits for its code workspace, so a
// remote fixed meanwhile counts: the settings page offers each clone of it
// its own button (workspaceSection). A folder git cannot read (not a
// repository) has no remotes, so no button.
func (c *Core) readRemotes() {
	c.mu.Lock()
	var dirs []string
	if len(c.wantedReposLocked()) > 0 {
		for id, w := range c.known {
			if w.Dir != "" && c.personalLocked(id) {
				dirs = append(dirs, w.Dir)
			}
		}
	}
	c.mu.Unlock()
	got := make(map[string]string, len(dirs))
	for _, dir := range dirs {
		ctx, cancel := context.WithTimeout(c.life(), 5*time.Second)
		out, _ := exec.CommandContext(ctx, "git", "-C", dir, "remote", "-v").Output()
		cancel()
		got[dir] = string(out)
	}
	c.mu.Lock()
	c.remotes = got
	c.mu.Unlock()
}

// personalLocked reports whether Alcove workspace id is still the
// person's: no org record of any kind; the caller holds mu.
func (c *Core) personalLocked(id string) bool {
	return c.st.Workspaces[id] == nil && c.st.Backups[id] == nil && c.st.RepoWorkspaces[id] == nil &&
		c.st.FileWorkspaces[id] == nil && c.st.Deleting[id] == ""
}

// remotesInclude reports whether `git remote -v` output has a remote for
// owner/name, over https or ssh, with or without .git.
func remotesInclude(remotes, repo string) bool {
	for _, line := range strings.Split(remotes, "\n") {
		f := strings.Fields(line)
		if len(f) < 2 {
			continue
		}
		u := strings.TrimSuffix(strings.TrimSuffix(f[1], "/"), ".git")
		if strings.HasSuffix(u, "/"+repo) || strings.HasSuffix(u, ":"+repo) {
			return true
		}
	}
	return false
}

package core

// Coding cards of organisation Issues (Charter ADR 0011 C5, code_delivery).
// When the organisation's Index hands a code Issue to the coding bot's
// organisation instance, the bot's executors run in the repository
// workspace this plugin owns (RepoWS), and Alcove commits their work. The
// push is ours: Alcove asks onCodeDelivery, and the commit goes to the
// Issue's generation branch (GET …/branch, issue-<id>[-gN]) with the
// member's own git credentials, never forced — Cloister holds no write
// credential, and the executor no organisation token. Then this plugin
// opens the pull request with the same credential, the member as its author
// (forgepull.go), or keeps the one already open on the branch; Cloister
// claims it by the branch name and keeps it as the Issue's delivery, which
// a status reads back. When the pull request cannot be opened, the push
// still stands: the answer is the compare page with Gitea's reason, for a
// person to open it by hand. Before a
// coding task starts, Alcove has us fetch the clone's origin (op fetch):
// the task's worktree starts from the remote default branch, and Alcove's
// own git has no credential for the organisation's Gitea.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"github.com/yiyiSmallti/precinct-dovetail/plugins/alcove/cloister/internal/cloister"
	alcove "github.com/yiyiSmallti/precinct-dovetail/sdk/alcove-plugin-go"
)

// errRemoteMoved is a push the remote branch refused as not a fast-forward.
var errRemoteMoved = errors.New("remote moved")

// CodeDelivery is onCodeDelivery.
func (c *Core) CodeDelivery(ctx context.Context, req alcove.CodeDelivery) (any, error) {
	if req.Op == "fetch" {
		return c.codeFetch(ctx, req)
	}
	p := req.Project
	if p.ProjectID == "" || p.IssueID == "" {
		return nil, errors.New("onCodeDelivery needs the project and the Issue")
	}
	c.mu.Lock()
	w := c.st.RepoWorkspaces[req.WorkspaceID]
	approved := c.st.DeviceState == "approved"
	c.mu.Unlock()
	if req.Op == "status" {
		return c.codeStatus(ctx, req)
	}
	if req.Op == "review" {
		return c.codeReview(ctx, req)
	}
	refuse := func(reason, detail string) (any, error) {
		return alcove.PublishResult{Reason: reason, Detail: detail}, nil
	}
	switch {
	case !approved:
		return refuse("org", "这台设备不是组织成员设备，不推送组织 Issue 的分支")
	case w == nil:
		return refuse("org", "这个工作区不是连廊插件管理的仓库工作区")
	case p.Repo != "" && w.Repo != p.Repo:
		return refuse("org", "工作区是 "+w.Repo+" 的 clone，Issue 的仓库是 "+p.Repo)
	case req.Head == "" || req.Worktree == "":
		return refuse("push_failed", "没有要推的提交")
	}
	var target branchTarget
	err := c.call(ctx, func(token string) error {
		return c.client().ProjectMutation(ctx, token, "GET", nil, &target, p.ProjectID, "issues", p.IssueID, "branch")
	})
	if err != nil {
		// The Issue moved on (another generation, not ours, not running):
		// the server says why.
		return refuse("push_failed", "连廊没有给出这个 Issue 的分支："+err.Error())
	}
	if target.Branch == "" || target.Repo.CloneURL == "" {
		return refuse("push_failed", "连廊没有给出推送的分支或仓库地址")
	}
	if p.Generation > 0 && target.Branch != issueBranch(p.IssueID, p.Generation) {
		return refuse("push_failed", "这个 Issue 已经重新派发（现在的分支是 "+target.Branch+"），这一代的提交不再推送")
	}
	pctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	if err := pushHead(pctx, req.Worktree, target.Repo.CloneURL, req.Head, target.Branch, c.forgeGitEnv(pctx, target.Repo.CloneURL)...); err != nil {
		if errors.Is(err, errRemoteMoved) {
			return refuse("remote_moved", "远端分支 "+target.Branch+" 有本地没有的提交（别人推过），没有强推")
		}
		return refuse("push_failed", err.Error())
	}
	c.logf("info", "pushed %s of Issue %s to %s", shortSHA(req.Head), p.IssueID, target.Branch)
	out := alcove.PublishResult{OK: true, URL: compareURL(target.Repo.WebURL, target.Base, target.Branch), Head: req.Head, RemoteBranch: target.Branch}
	// The pull request, as the member: the rework of a later push, or a
	// retry, finds it open and keeps it.
	title := c.issueTitle(pctx, p.ProjectID, p.IssueID, req.Title)
	pr, err := c.openPull(pctx, pullTarget{Owner: target.Repo.Owner, Name: target.Repo.Name, WebURL: target.Repo.WebURL, Head: target.Branch, Base: target.Base,
		Title: title, Body: c.pullBody(title, p.IssueID, p.Generation, target.Branch, req.Body, req.Worktree, w.Dir)})
	if err != nil {
		c.logf("warn", "Issue %s: %s is pushed, no pull request: %s", p.IssueID, target.Branch, err.Error())
		out.Detail = "没能用你的 Gitea 账号开 PR：" + err.Error()
		return out, nil
	}
	if pr.Opened {
		c.logf("info", "opened pull request #%d of Issue %s as %s", pr.Number, p.IssueID, pr.Author)
	}
	out.URL, out.Number = pr.URL, pr.Number
	return out, nil
}

// codeFetch is op fetch: origin's default branch, fetched into the
// repository workspace's clone with the member's Gitea credential, for a
// coding task's worktree to start from. The credential stays in git's
// environment (forgeGitEnv): never in .git/config, a file, a log line or
// the answer.
func (c *Core) codeFetch(ctx context.Context, req alcove.CodeDelivery) (any, error) {
	c.mu.Lock()
	w := c.st.RepoWorkspaces[req.WorkspaceID]
	approved := c.st.DeviceState == "approved"
	c.mu.Unlock()
	refuse := func(reason string) (any, error) { return alcove.FetchResult{Reason: reason}, nil }
	switch {
	case !approved:
		return refuse("这台设备不是组织成员设备，不取组织仓库")
	case w == nil:
		return refuse("这个工作区不是连廊插件管理的仓库工作区")
	case !sameDir(req.Worktree, w.Dir):
		return refuse("要取的文件夹不是工作区 " + w.Name + " 的仓库")
	}
	fctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	origin, err := repoGit(fctx, w.Dir, nil, "remote", "get-url", "origin")
	if err != nil {
		return refuse("仓库没有远端 origin")
	}
	// The same credential push uses, an OAuth token about to run out renewed first.
	env := c.forgeGitEnv(fctx, origin)
	branch := ""
	out, err := repoGit(fctx, w.Dir, env, "ls-remote", "--symref", "origin", "HEAD")
	if err != nil {
		return refuse(err.Error())
	}
	for _, line := range strings.Split(out, "\n") {
		if rest, ok := strings.CutPrefix(line, "ref: refs/heads/"); ok {
			if name, _, ok := strings.Cut(rest, "\t"); ok && name != "" {
				branch = name
			}
		}
	}
	if branch == "" {
		return refuse("认不出远端的默认分支")
	}
	if _, err := repoGit(fctx, w.Dir, env, "fetch", "--quiet", "origin"); err != nil {
		return refuse(err.Error())
	}
	// A single-branch clone's configured fetch skips the default branch: fetch it by name.
	if _, err := repoGit(fctx, w.Dir, env, "fetch", "--quiet", "origin", "+refs/heads/"+branch+":refs/remotes/origin/"+branch); err != nil {
		return refuse(err.Error())
	}
	sha, err := repoGit(fctx, w.Dir, nil, "rev-parse", "--verify", "refs/remotes/origin/"+branch+"^{commit}")
	if err != nil {
		return refuse("远端没有默认分支 " + branch)
	}
	c.logf("info", "fetched %s of %s: %s", branch, w.Repo, shortSHA(sha))
	return alcove.FetchResult{OK: true, Branch: branch, SHA: sha}, nil
}

// repoGit runs git in dir with env added, never prompting; a failure is
// git's own words.
func repoGit(ctx context.Context, dir string, env []string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	cmd.Env = append(append(os.Environ(), "GIT_TERMINAL_PROMPT=0"), env...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("git %s：%s", args[0], withoutUserinfo(strings.TrimSpace(string(out))))
	}
	return strings.TrimSpace(string(out)), nil
}

// urlUserinfo is the user and password part of a URL in a text.
var urlUserinfo = regexp.MustCompile(`(?i)\b([a-z][a-z0-9+.-]*://)[^\s/@'"]+@`)

// withoutUserinfo takes every URL's user and password out of git's words:
// a remote written with a token in it (https://user:token@host/…) is
// quoted in its errors, which go to the task panel, the card and the
// organisation's board.
func withoutUserinfo(text string) string {
	return urlUserinfo.ReplaceAllString(text, "${1}***@")
}

// branchTarget is GET /v1/projects/{p}/issues/{id}/branch.
type branchTarget struct {
	Branch string `json:"branch"`
	Base   string `json:"base"`
	Repo   struct {
		Owner    string `json:"owner"`
		Name     string `json:"name"`
		CloneURL string `json:"clone_url"`
		WebURL   string `json:"web_url"`
	} `json:"repo"`
}

// codeStatus is the Issue's code delivery of this generation as a pull
// request: none until it is open and Cloister claimed it.
func (c *Core) codeStatus(ctx context.Context, req alcove.CodeDelivery) (any, error) {
	out := alcove.PRStatus{State: "none", Checks: []alcove.PRCheck{}, Threads: []alcove.PRThread{}}
	d, err := c.codeDeliveryOf(ctx, req.Project)
	if err != nil {
		return nil, err
	}
	if d == nil || d.Reference.PR == 0 {
		return out, nil
	}
	out.URL = d.Reference.URL
	switch d.State {
	case "merged", "closed":
		out.State = d.State
	default:
		out.State = "open"
	}
	if d.CI != "" {
		out.Checks = append(out.Checks, alcove.PRCheck{Name: "ci", State: d.CI})
	}
	return out, nil
}

// codeDeliveryOf is the Issue's latest code delivery on the project board
// (of p's generation when it names one), nil when there is none.
func (c *Core) codeDeliveryOf(ctx context.Context, p alcove.CodeDeliveryProject) (*cloister.Delivery, error) {
	var board cloister.ProjectBoard
	err := c.call(ctx, func(token string) (err error) {
		board, err = c.client().ProjectBoard(ctx, token, p.ProjectID)
		return err
	})
	if err != nil {
		return nil, err
	}
	var d *cloister.Delivery
	for i := range board.Deliveries {
		x := &board.Deliveries[i]
		if x.IssueID != p.IssueID || x.Kind != "code" || (p.Generation > 0 && x.Generation != p.Generation) {
			continue
		}
		if d == nil || x.Round > d.Round {
			d = x
		}
	}
	return d, nil
}

// pushHead pushes commit head of the worktree at dir to branch at remote,
// without force. Git runs with the member's own environment and credential
// helpers and never prompts.
func pushHead(ctx context.Context, dir, remote, head, branch string, env ...string) error {
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		return fmt.Errorf("worktree 文件夹已不存在：%s", dir)
	}
	cmd := exec.CommandContext(ctx, "git", "push", "--porcelain", remote, head+":refs/heads/"+branch)
	cmd.Dir = dir
	cmd.Env = append(append(os.Environ(), "GIT_TERMINAL_PROMPT=0"), env...)
	out, err := cmd.CombinedOutput()
	if err == nil {
		return nil
	}
	s := string(out)
	if strings.Contains(s, "non-fast-forward") || strings.Contains(s, "fetch first") || strings.Contains(s, "[rejected]") {
		return errRemoteMoved
	}
	return fmt.Errorf("git push：%s", withoutUserinfo(strings.TrimSpace(s)))
}

func shortSHA(s string) string {
	if len(s) > 12 {
		return s[:12]
	}
	return s
}

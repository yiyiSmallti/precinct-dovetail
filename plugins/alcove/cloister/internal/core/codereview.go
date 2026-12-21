package core

// Reviewing an organisation code Issue's pull request from the bot's
// conversation in Alcove (onCodeDelivery op review), so the member never
// has to open Gitea for it (2026-12-21): the pull request's diff to read,
// merging it with the member's own Gitea credential (the token they push
// and open pull requests with), or asking for changes, which goes to the
// Issue through the project API and back to the bot as a person's rework,
// the way a Gitea request for changes does. Cloister learns of a merge from
// Gitea's webhook and completes the Issue; nothing here writes the board.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/yiyiSmallti/precinct-dovetail/plugins/alcove/cloister/internal/cloister"
	alcove "github.com/yiyiSmallti/precinct-dovetail/sdk/alcove-plugin-go"
)

// CodeReview answers op review: OK with the delivery as it stands, or why
// not in Detail, for the member to read.
type CodeReview struct {
	// Op is always "review": Alcove tells this answer from an older
	// plugin's, which takes op review for a push it refuses.
	Op     string `json:"op"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail,omitempty"`
	URL    string `json:"url,omitempty"`
	Number int    `json:"number,omitempty"`
	// State is the delivery's: open, approved, changes_requested, merged
	// or closed; CI its checks' result.
	State string `json:"state,omitempty"`
	CI    string `json:"ci,omitempty"`
	Head  string `json:"head,omitempty"`
	// Diff is the pull request's unified diff (action diff), cut at
	// reviewDiffMax bytes when Truncated.
	Diff      string `json:"diff,omitempty"`
	Truncated bool   `json:"truncated,omitempty"`
}

// reviewDiffMax bounds the diff sent to the conversation.
const reviewDiffMax = 512 << 10

// reviewTextMax bounds the changes a member asks for.
const reviewTextMax = 4000

func (c *Core) codeReview(ctx context.Context, req alcove.CodeDelivery) (any, error) {
	c.mu.Lock()
	approved := c.st.DeviceState == "approved"
	c.mu.Unlock()
	refuse := func(detail string) (any, error) { return CodeReview{Op: "review", Detail: detail}, nil }
	if !approved {
		return refuse("这台设备不是组织成员设备")
	}
	rctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	d, err := c.codeDeliveryOf(rctx, req.Project)
	if err != nil {
		return refuse("没读到连廊上的交付：" + err.Error())
	}
	if d == nil || d.Reference.PR == 0 {
		return refuse("这个 Issue 还没有 PR")
	}
	out := CodeReview{Op: "review", OK: true, URL: d.Reference.URL, Number: d.Reference.PR, State: d.State, CI: d.CI, Head: d.Reference.SHA}
	settled := d.State == "merged" || d.State == "closed"
	switch req.Action {
	case "diff":
		g, err := c.deliveryPulls(rctx, d)
		if err != nil {
			return refuse(err.Error())
		}
		var diff string
		if _, err := g.do(rctx, "GET", "/pulls/"+strconv.Itoa(d.Reference.PR)+".diff", nil, &diff); err != nil {
			return refuse("没读到 PR 的改动：" + err.Error())
		}
		if len(diff) > reviewDiffMax {
			cut := strings.LastIndexByte(diff[:reviewDiffMax], '\n')
			diff, out.Truncated = diff[:cut+1], true
		}
		out.Diff = diff
		return out, nil
	case "merge":
		switch {
		case settled:
			return refuse("这个 PR 已经" + map[string]string{"merged": "合并", "closed": "关闭"}[d.State] + "了")
		case d.CI == "failure":
			return refuse("CI 没通过，没有合并")
		}
		g, err := c.deliveryPulls(rctx, d)
		if err != nil {
			return refuse(err.Error())
		}
		// The repository's own default way of merging, as its merge button does.
		var repo struct {
			Style string `json:"default_merge_style"`
		}
		if _, err := g.do(rctx, "GET", "", nil, &repo); err != nil {
			return refuse("没读到仓库设置：" + err.Error())
		}
		if repo.Style == "" {
			repo.Style = "merge"
		}
		body := map[string]any{"Do": repo.Style}
		if d.Reference.SHA != "" {
			// Only the head that was reviewed: a push after it makes Gitea refuse.
			body["head_commit_id"] = d.Reference.SHA
		}
		if _, err := g.do(rctx, "POST", "/pulls/"+strconv.Itoa(d.Reference.PR)+"/merge", body, nil); err != nil {
			return refuse("Gitea 没有合并：" + err.Error())
		}
		c.logf("info", "merged pull request #%d of Issue %s as the member", d.Reference.PR, d.IssueID)
		c.wakeProjects()
		out.State = "merged"
		return out, nil
	case "changes":
		text := strings.TrimSpace(req.Text)
		switch {
		case settled:
			return refuse("这个 PR 已经结束，不能再要求修改")
		case d.State != "open" && d.State != "approved":
			return refuse("这一版已经在修改中")
		case text == "":
			return refuse("请写要修改什么")
		case utf8.RuneCountInString(text) > reviewTextMax:
			return refuse(fmt.Sprintf("修改意见最多 %d 字", reviewTextMax))
		}
		err := c.call(rctx, func(token string) error {
			return c.client().ProjectMutation(rctx, token, "POST", map[string]string{"action": "changes_requested", "delivery_id": d.ID, "text": text},
				nil, req.Project.ProjectID, "issues", req.Project.IssueID, "reviews")
		})
		if err != nil {
			if code := cloister.Status(err); code == http.StatusConflict {
				c.wakeProjects()
				return refuse("这一版已经不是待评审的交付（可能刚推了新提交或已经结束）")
			}
			return refuse("连廊没有收下修改意见：" + err.Error())
		}
		c.wakeProjects()
		out.State = "changes_requested"
		return out, nil
	}
	return nil, errors.New("onCodeDelivery review: unknown action " + strconv.Quote(req.Action))
}

// deliveryPulls is Gitea's pull request API of the delivery's repository,
// as the member, when the member's credential is for the Gitea the pull
// request is on.
func (c *Core) deliveryPulls(ctx context.Context, d *cloister.Delivery) (memberPulls, error) {
	f := c.renewForge(ctx)
	if f == nil || f.Token == "" || f.BaseURL == "" {
		return memberPulls{}, errors.New("这台设备还没有你的 Gitea 凭据（在连廊设置页绑定 Gitea 账号）")
	}
	base := strings.TrimRight(f.BaseURL, "/")
	owner, name, _ := strings.Cut(d.Reference.Repo, "/")
	if !repoSegment.MatchString(owner) || !repoSegment.MatchString(name) {
		return memberPulls{}, errors.New("连廊给的仓库名不完整")
	}
	if !strings.HasPrefix(d.Reference.URL, base+"/") {
		// The token goes to the Gitea it is for and nowhere else.
		return memberPulls{}, fmt.Errorf("PR %s 不在你的 Gitea 凭据所属的站点 %s 上，凭据不发往别处", d.Reference.URL, base)
	}
	return memberPulls{base: base, token: f.Token, repo: owner + "/" + name,
		http: http.Client{Timeout: 60 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}, nil
}

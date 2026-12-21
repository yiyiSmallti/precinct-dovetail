package core

// The pull request of an organisation Issue's branch (Charter ADR 0011 C5,
// ADR 0008). Once the branch is pushed, this plugin opens the pull request
// on the organisation's Gitea with the member's own credential, the device
// token git pushed with (forgeGitEnv), so its author is the member: never a
// bot, the project reader or an administrator, whose credentials this
// plugin does not hold. An open pull request of the branch into the same
// base that is already there (a rework pushed again, a retried push, one
// the member opened by hand) is the one kept: one branch, one pull request.
// Cloister claims it by the branch name, as it claims one a person opens.
// A refusal (no credential, a site policy's 403, the network) comes back
// once, in Gitea's own words; the branch stays pushed, and the caller gives
// the compare page for a person to open it by hand. Nothing here retries.

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// pullTarget is what a pull request is opened for: the repository (its
// owner and name, and its page, which must be under the Gitea the member's
// credential is for), the pushed branch and the base it goes into.
type pullTarget struct {
	Owner, Name, WebURL string
	Head, Base          string
	Title, Body         string
}

// pullRef is the pull request kept for a branch: Opened when this call
// opened it, false when it was already open.
type pullRef struct {
	Number int
	URL    string
	Author string
	Opened bool
}

// giteaPull is the part of Gitea's pull request this plugin reads.
type giteaPull struct {
	Number  int    `json:"number"`
	HTMLURL string `json:"html_url"`
	State   string `json:"state"`
	User    struct {
		Login string `json:"login"`
	} `json:"user"`
	Head struct {
		Ref  string `json:"ref"`
		Repo *struct {
			FullName string `json:"full_name"`
		} `json:"repo"`
	} `json:"head"`
	Base struct {
		Ref string `json:"ref"`
	} `json:"base"`
}

// pullPages bounds the search for an open pull request of the branch: 20
// pages of 50 open pull requests.
const pullPages = 20

// openPull keeps one open pull request of t.Head into t.Base: the one
// already open, or a new one opened as the member. The error is why not,
// for a person to read.
func (c *Core) openPull(ctx context.Context, t pullTarget) (pullRef, error) {
	f := c.renewForge(ctx)
	if f == nil || f.Token == "" || f.BaseURL == "" {
		return pullRef{}, errors.New("这台设备还没有你的 Gitea 凭据（在连廊设置页绑定或开通 Gitea 账号后，推送和开 PR 都用它）")
	}
	base := strings.TrimRight(f.BaseURL, "/")
	if !strings.HasPrefix(t.WebURL, base+"/") {
		// The token goes to the Gitea it is for and nowhere else.
		return pullRef{}, fmt.Errorf("仓库 %s 不在你的 Gitea 凭据所属的站点 %s 上，凭据不发往别处", t.WebURL, base)
	}
	if !repoSegment.MatchString(t.Owner) || !repoSegment.MatchString(t.Name) || t.Head == "" || t.Base == "" {
		return pullRef{}, errors.New("连廊给的仓库或分支不完整")
	}
	g := memberPulls{base: base, token: f.Token, repo: t.Owner + "/" + t.Name,
		http: http.Client{Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	if pr, ok, err := g.find(ctx, t.Head, t.Base); err != nil || ok {
		return pr, err
	}
	pr, status, err := g.create(ctx, t)
	if status == http.StatusConflict {
		// Opened meanwhile (Gitea keeps one open pull request per branch and base): that one.
		if found, ok, ferr := g.find(ctx, t.Head, t.Base); ferr == nil && ok {
			return found, nil
		}
	}
	return pr, err
}

// memberPulls is Gitea's pull request API for one repository, as the member.
// It never follows a redirect, so the token stays with base.
type memberPulls struct {
	base, token, repo string
	http              http.Client
}

// find is the open pull request of head (in this repository) into base.
func (g memberPulls) find(ctx context.Context, head, base string) (pullRef, bool, error) {
	for page := 1; page <= pullPages; page++ {
		var list []giteaPull
		if _, err := g.do(ctx, "GET", "/pulls?state=open&limit=50&page="+strconv.Itoa(page), nil, &list); err != nil {
			return pullRef{}, false, fmt.Errorf("没能查这个分支是否已有开着的 PR：%w", err)
		}
		if len(list) == 0 {
			return pullRef{}, false, nil
		}
		for _, p := range list {
			if p.State != "open" || p.Head.Ref != head || p.Base.Ref != base || p.Number <= 0 {
				continue
			}
			// A fork's branch of the same name is not this one.
			if p.Head.Repo != nil && p.Head.Repo.FullName != "" && !strings.EqualFold(p.Head.Repo.FullName, g.repo) {
				continue
			}
			return g.ref(p, false), true, nil
		}
	}
	return pullRef{}, false, nil
}

// create opens the pull request; status is Gitea's answer (0 when none came).
func (g memberPulls) create(ctx context.Context, t pullTarget) (pullRef, int, error) {
	var p giteaPull
	status, err := g.do(ctx, "POST", "/pulls", map[string]string{"head": t.Head, "base": t.Base, "title": t.Title, "body": t.Body}, &p)
	if err != nil {
		return pullRef{}, status, fmt.Errorf("Gitea 没有开 PR：%w", err)
	}
	if p.Number <= 0 {
		return pullRef{}, status, errors.New("Gitea 回的 PR 没有编号")
	}
	return g.ref(p, true), status, nil
}

func (g memberPulls) ref(p giteaPull, opened bool) pullRef {
	link := p.HTMLURL
	if link == "" {
		link = g.base + "/" + g.repo + "/pulls/" + strconv.Itoa(p.Number)
	}
	return pullRef{Number: p.Number, URL: link, Author: p.User.Login, Opened: opened}
}

// do calls /api/v1/repos/<repo><path> with the member's token. A refusal is
// Gitea's status and message, as Gitea said them (a site policy's 403
// reads "Site policy: read-only identity"). out *string takes the answer as
// it came (a .diff), anything else its JSON.
func (g memberPulls) do(ctx context.Context, method, path string, body, out any) (int, error) {
	var data io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return 0, err
		}
		data = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, g.base+"/api/v1/repos/"+g.repo+path, data)
	if err != nil {
		return 0, errors.New("Gitea 地址无效")
	}
	req.Header.Set("Authorization", "token "+g.token)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := g.http.Do(req)
	if err != nil {
		return 0, fmt.Errorf("连不上 Gitea：%s", withoutUserinfo(strings.ReplaceAll(err.Error(), g.token, "***")))
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(res.Body, 4<<20))
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		var m struct {
			Message string `json:"message"`
		}
		msg := strings.TrimSpace(string(raw))
		if json.Unmarshal(raw, &m) == nil && m.Message != "" {
			msg = m.Message
		}
		if r := []rune(msg); len(r) > 300 {
			msg = string(r[:300]) + "…"
		}
		msg = withoutUserinfo(strings.ReplaceAll(msg, g.token, "***"))
		if msg == "" {
			msg = http.StatusText(res.StatusCode)
		}
		return res.StatusCode, fmt.Errorf("HTTP %d：%s", res.StatusCode, msg)
	}
	if text, ok := out.(*string); ok {
		*text = string(raw)
		return res.StatusCode, nil
	}
	if out != nil && json.Unmarshal(raw, out) != nil {
		return res.StatusCode, fmt.Errorf("HTTP %d：Gitea 的回答读不懂", res.StatusCode)
	}
	return res.StatusCode, nil
}

// issueTitle is the Issue's own title on the project board, or fallback
// when the board does not say.
func (c *Core) issueTitle(ctx context.Context, project, issue, fallback string) string {
	bctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	var title string
	_ = c.call(bctx, func(token string) error {
		board, err := c.client().ProjectBoard(bctx, token, project)
		if err != nil {
			return err
		}
		for _, x := range board.Issues {
			if x.ID == issue {
				title = strings.TrimSpace(x.Title)
			}
		}
		return nil
	})
	switch {
	case title != "":
		return title
	case strings.TrimSpace(fallback) != "":
		return strings.TrimSpace(fallback)
	}
	return "Issue " + issue
}

// pullBody is the pull request's description: the organisation Issue it
// delivers, then the lead's account of the delivery, with no credential
// and no path of this device in it (dirs: the worktree and the clone,
// shown relative to the repository).
func (c *Core) pullBody(title, issue string, generation int, branch, notes string, dirs ...string) string {
	gen := ""
	if generation > 1 {
		gen = fmt.Sprintf("，第 %d 次派发", generation)
	}
	notes = strings.TrimSpace(c.scrub(notes, dirs...))
	if notes == "" {
		notes = "（这次推送没有附说明）"
	}
	return fmt.Sprintf("对应组织 Issue：%s（Issue %s%s）\n连廊按分支 %s 认领这个 PR，记为这个 Issue 的交付；合并由人来。\n\n## 主理的交付说明\n\n%s",
		title, issue, gen, branch, notes)
}

// scrub takes out of a text that leaves this device for Gitea the
// credentials this plugin holds (the member's Gitea token and its Basic
// form, the organisation's tokens), a URL's user and password, and this
// device's paths: dirs (a worktree, the clone) become paths in the
// repository, the plugin's data folder and the home folder are named, not
// spelled out.
func (c *Core) scrub(text string, dirs ...string) string {
	c.mu.Lock()
	secrets := []string{c.token, c.st.RefreshToken}
	if f := c.st.Forge; f != nil && f.Token != "" {
		secrets = append(secrets, f.Token, base64.StdEncoding.EncodeToString([]byte(f.Login+":"+f.Token)))
	}
	c.mu.Unlock()
	for _, s := range secrets {
		if len(s) >= 8 {
			text = strings.ReplaceAll(text, s, "***")
		}
	}
	text = withoutUserinfo(text)
	var paths []string
	for _, d := range dirs {
		if d == "" {
			continue
		}
		paths = append(paths, filepath.Clean(d))
		if real, err := filepath.EvalSymlinks(d); err == nil && real != filepath.Clean(d) {
			paths = append(paths, real)
		}
	}
	// A worktree may sit inside the clone: the longer path first.
	sort.Slice(paths, func(i, j int) bool { return len(paths[i]) > len(paths[j]) })
	for _, d := range paths {
		text = strings.ReplaceAll(text, d+string(filepath.Separator), "")
		text = strings.ReplaceAll(text, d, ".")
	}
	if c.cfg.DataDir != "" {
		text = strings.ReplaceAll(text, filepath.Clean(c.cfg.DataDir), "<Alcove 数据目录>")
	}
	if home, err := os.UserHomeDir(); err == nil && len(home) > 1 {
		text = strings.ReplaceAll(text, home, "~")
	}
	return text
}

// compareURL is the compare page of branch against base: where a person
// opens the pull request by hand.
func compareURL(web, base, branch string) string {
	return strings.TrimRight(web, "/") + "/compare/" + url.PathEscape(base) + "..." + url.PathEscape(branch)
}

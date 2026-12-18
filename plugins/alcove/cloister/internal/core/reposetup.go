package core

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"sort"
	"strings"
	"time"

	alcove "github.com/yiyiSmallti/precinct-dovetail/sdk/alcove-plugin-go"
)

type forgeAccount struct {
	ID    int64  `json:"id"`
	Login string `json:"login"`
}

type repoSetup struct {
	Base                        string `json:"base_url"`
	Owner, Reader, CI, Reviewer forgeAccount
	direct                      bool
	folders                     []projectOption
}

var repoSegment = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,99}$`)

func (a forgeAccount) valid() bool { return a.ID > 0 && repoSegment.MatchString(a.Login) }
func (s repoSetup) valid() bool {
	u, err := url.Parse(s.Base)
	return err == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil && u.RawQuery == "" && u.Fragment == "" && s.Owner.valid() && s.Reader.valid() && s.Owner.ID != s.Reader.ID
}

func (v projectView) repositoryForm(hero projectSection) []projectSection {
	s := v.setup
	hero.Title = "创建私有仓库"
	hero.Description = "项目「" + v.project.Name + "」 · " + s.Base + " · 所有者 " + s.Owner.Login
	hero.Fields = []projectField{projectButton("project.page:"+pageSettings, "返回成员与设置", "")}
	form := projectSection{Title: "仓库设置", Place: "main"}
	action := func(op, label, style string) projectField {
		return projectButton("project.repo"+op+":"+v.project.ID, label, style)
	}
	name := projectField{ID: "new_repo", Type: "text", Label: "仓库名称", Placeholder: "例如 student-search"}
	if s.direct {
		form.Description = "初始化 main 和 README，授予 " + s.Reader.Login + " 只读权限，再绑定到此项目。"
	} else {
		form.Description = "本设备未获 Gitea 建仓授权。请在 Gitea 用 " + s.Owner.Login + " 创建私有仓库，初始化 README，给 " + s.Reader.Login + " 只读权限。回来填写仓库名称并继续。"
		form.Fields = append(form.Fields, action("Create", "打开 Gitea 建仓页", ""))
	}
	form.Fields = append(form.Fields, name)
	if s.CI.valid() && s.Reviewer.valid() {
		label := "给 CI 账号 " + s.CI.Login + " 和审核账号 " + s.Reviewer.Login + " 协作者写入权限"
		if s.direct {
			form.Fields = append(form.Fields, projectField{ID: "repo_bots", Type: "toggle", Label: label, Value: false, Help: "仅用于本次新建的仓库。CI 状态回写另需站点委托。"})
		} else {
			form.Description += " 如需自动检查，请在该仓库的协作者设置中" + label + "。"
		}
	}
	if len(s.folders) > 0 {
		form.Fields = append(form.Fields, projectField{ID: "repo_folder", Type: "select", Label: "本机代码工作区", Options: append([]projectOption{{"", "暂不设置"}}, s.folders...), Help: "请选择专用空文件夹。将自动克隆并交由组织管理，退出组织时会删除该文件夹。未授权的设备使用本机 Git 登录。"})
	}
	if s.direct {
		form.Fields = append(form.Fields, action("Create", "创建并绑定", "primary"))
	}
	form.Fields = append(form.Fields, action("Finish", "继续绑定并设置工作区", ""))
	return []projectSection{hero, form}
}

// This client never receives a Cloister credential. The device's Gitea grant is
// usable only at its own base URL. Do not follow redirects or expose API bodies.
type memberForge struct {
	base  string
	grant Forge
	http  http.Client
}

func (f memberForge) request(ctx context.Context, method, path string, body, out any) error {
	var data []byte
	if body != nil {
		var err error
		data, err = json.Marshal(body)
		if err != nil {
			return err
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, f.base+"/api/v1"+path, bytes.NewReader(data))
	if err != nil {
		return errors.New("Gitea 请求地址无效")
	}
	req.Header.Set("Authorization", "token "+f.grant.Token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := f.http.Do(req)
	if err != nil {
		return errors.New("无法连接 Gitea，请先确认仓库是否已创建")
	}
	defer resp.Body.Close()
	if resp.StatusCode == 409 {
		return errors.New("仓库名已存在，未改动已有仓库。确认归属后可继续绑定")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("Gitea 返回 HTTP %d，请检查账号和仓库权限", resp.StatusCode)
	}
	if out != nil && json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(out) != nil {
		return errors.New("无法核对 Gitea 返回的仓库信息")
	}
	return nil
}

func (f memberForge) create(ctx context.Context, s repoSetup, name string, bots bool) error {
	if !s.valid() || !s.direct || f.base != s.Base || strings.TrimRight(f.grant.BaseURL, "/") != s.Base || f.grant.Login != s.Owner.Login || f.grant.Token == "" || !validRepoName(name) {
		return errors.New("请重新核对仓库名称和设备授权")
	}
	f.http.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	var me forgeAccount
	if err := f.request(ctx, "GET", "/user", nil, &me); err != nil {
		return err
	}
	if me != s.Owner {
		return errors.New("当前 Gitea 身份与连廊映射不一致")
	}
	accounts := []forgeAccount{s.Reader}
	if bots {
		accounts = append(accounts, s.CI, s.Reviewer)
	}
	seen := map[int64]bool{me.ID: true}
	for _, a := range accounts {
		if !a.valid() || seen[a.ID] {
			return errors.New("组织的 Gitea 协作者配置不完整或重复")
		}
		seen[a.ID] = true
		var actual forgeAccount
		if err := f.request(ctx, "GET", "/users/"+a.Login, nil, &actual); err != nil {
			return fmt.Errorf("无法核对 %s：%w", a.Login, err)
		}
		if actual != a {
			return fmt.Errorf("协作者 %s 身份已变化，已停止建仓", a.Login)
		}
	}
	var created struct {
		ID       int64
		FullName string `json:"full_name"`
		Private  bool
		Owner    forgeAccount
	}
	err := f.request(ctx, "POST", "/user/repos", map[string]any{"name": name, "private": true, "auto_init": true, "default_branch": "main"}, &created)
	if err != nil {
		return err
	}
	full := s.Owner.Login + "/" + name
	if created.ID <= 0 || created.FullName != full || created.Owner != me || !created.Private {
		return errors.New("无法核实新私库，未添加任何协作者，请在 Gitea 检查")
	}
	for i, a := range accounts {
		perm := "read"
		if i > 0 {
			perm = "write"
		}
		if err := f.request(ctx, "PUT", "/repos/"+full+"/collaborators/"+a.Login, map[string]string{"permission": perm}, nil); err != nil {
			return fmt.Errorf("已创建 %s，添加 %s 失败。请在 Gitea 核对协作者权限后继续绑定：%w", full, a.Login, err)
		}
	}
	return nil
}

func validRepoName(name string) bool {
	return repoSegment.MatchString(name) && !strings.HasSuffix(strings.ToLower(name), ".git") && !strings.HasSuffix(name, ".")
}

// Caller holds c.mu. Never offer a workspace pending removal.
func (c *Core) availableRepoFolder(w alcove.Workspace) bool {
	for _, b := range c.st.Backups {
		if overlapsFolder(w.Dir, b.Dir) {
			return false
		}
	}
	id := w.ID
	return id != "" && (w.Owner == "" || w.Owner == "personal") && w.Dir != "" && c.st.Deleting[id] == "" &&
		c.st.RepoWorkspaces[id] == nil && c.st.FileWorkspaces[id] == nil && c.st.Workspaces[id] == nil
}

func (c *Core) setupRepository(ctx context.Context, v projectView, op string, values map[string]any) error {
	client := c.client()
	var s repoSetup
	if err := c.call(ctx, func(token string) error {
		return client.ProjectMutation(ctx, token, "GET", nil, &s, v.project.ID, "repo-setup")
	}); err != nil {
		return fmt.Errorf("读取建仓配置失败，请检查连廊版本与账号映射：%w", err)
	}
	s.Base = strings.TrimRight(s.Base, "/")
	if !s.valid() {
		return errors.New("请检查组织 Gitea 地址与项目只读账号")
	}
	c.renewForge(ctx)
	c.mu.Lock()
	var grant Forge
	if f := c.st.Forge; f != nil && f.DeviceID == c.st.DeviceID && f.Login == s.Owner.Login && strings.TrimRight(f.BaseURL, "/") == s.Base && f.Token != "" {
		grant = *f
		s.direct = true
	}
	if ctx.Err() != nil || c.st.DeviceState != "approved" {
		c.mu.Unlock()
		return errors.New("组织连接已变化")
	}
	if op == "project.repoSetup" {
		for id, w := range c.known {
			if c.availableRepoFolder(w) {
				s.folders = append(s.folders, projectOption{id, w.Dir})
			}
		}
		sort.Slice(s.folders, func(i, j int) bool { return s.folders[i].Label < s.folders[j].Label })
		c.project.setup, c.project.page, c.project.err, c.project.status = s, "repo-setup", "", ""
		c.mu.Unlock()
		c.publishProjectPage()
		return nil
	}
	c.mu.Unlock()
	old := v.setup
	if v.page != "repo-setup" || s.Base != old.Base || s.Owner != old.Owner || s.Reader != old.Reader || s.CI != old.CI || s.Reviewer != old.Reviewer || s.direct != old.direct {
		return errors.New("建仓配置已变化，请返回成员与设置重新打开")
	}
	create := op == "project.repoCreate"
	if create && !s.direct {
		if c.cfg.OpenURL == nil {
			return fmt.Errorf("请在浏览器打开 %s/repo/create", s.Base)
		}
		return c.cfg.OpenURL(s.Base + "/repo/create")
	}
	raw, _ := values["new_repo"].(string)
	name := strings.TrimSpace(raw)
	if !validRepoName(name) {
		return errors.New("仓库名请使用 1–100 位字母、数字、点、短横线或下划线，以字母或数字开头，不能以点或 .git 结尾")
	}
	full := s.Owner.Login + "/" + name
	folder, _ := values["repo_folder"].(string)
	var ws alcove.Workspace
	if folder != "" {
		list, err := c.h.WorkspaceList(ctx)
		if err != nil {
			return err
		}
		for _, w := range list {
			for _, opt := range old.folders {
				if w.ID == folder && opt.Value == folder && w.Dir == opt.Label {
					ws = w
				}
			}
		}
		c.mu.Lock()
		available := c.availableRepoFolder(ws)
		linked := c.repoWorkspaceLocked(full) != nil
		c.mu.Unlock()
		if linked {
			return errors.New("该仓库已经有关联的代码工作区")
		}
		if !available || safeDir(ws.Dir) != nil {
			return errors.New("请选择可用的个人工作区")
		}
		entries, err := os.ReadDir(ws.Dir)
		if err != nil || len(entries) != 0 {
			return errors.New("请选择专用的空工作区，已有文件不会被覆盖")
		}
	}
	if create {
		if v.hasRepo(full) {
			return errors.New("此仓库已绑定，请直接继续设置工作区")
		}
		f := memberForge{base: s.Base, grant: grant, http: http.Client{Timeout: 30 * time.Second}}
		if c.cfg.HTTP != nil {
			f.http.Transport = c.cfg.HTTP.Transport
		}
		bots, _ := values["repo_bots"].(bool)
		if err := f.create(ctx, s, name, bots); err != nil {
			return err
		}
	}
	if !v.hasRepo(full) {
		err := c.call(ctx, func(token string) error {
			return client.ProjectMutation(ctx, token, "POST", map[string]string{"owner": s.Owner.Login, "repo": name}, nil, v.project.ID, "repos")
		})
		if err != nil {
			c.wakeProjects()
			return fmt.Errorf("请确认 %s 已创建并给 %s 只读权限，再继续绑定：%w", full, s.Reader.Login, err)
		}
	}
	status := full + " 已绑定"
	if folder != "" {
		remote := s.Base + "/" + full + ".git"
		cmd := exec.CommandContext(ctx, "git", "-c", "http.followRedirects=false", "clone", "--", remote, ws.Dir)
		cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
		if s.direct {
			cmd.Env = append(cmd.Env, c.forgeGitEnv(ctx, remote)...)
		}
		if err := cmd.Run(); err != nil {
			c.wakeProjects()
			return errors.New(status + "，克隆失败，请确认 Git 读权限和工作区为空后继续")
		}
		if err := c.markRepo(ctx, ws, full); err != nil {
			c.mu.Lock()
			if c.st.WantedRepos == nil {
				c.st.WantedRepos = map[string]bool{}
			}
			c.st.WantedRepos[full] = true
			c.mu.Unlock()
			c.refreshUI()
			c.wakeProjects()
			return fmt.Errorf("%s，仓库已克隆，请在组织设置完成关联：%w", status, err)
		}
		status += "，已设置代码工作区"
		c.refreshUI()
	}
	c.mu.Lock()
	c.project.page = pageSettings
	c.project.setup = repoSetup{}
	c.mu.Unlock()
	c.loadProjectView(ctx, v.project.ID, status)
	return nil
}

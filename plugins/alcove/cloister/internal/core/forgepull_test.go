package core

// The pull request of an organisation Issue's pushed branch, opened by this
// plugin as the member (forgepull.go), against a stand-in Gitea that serves
// the repository over smart HTTP (git http-backend) and Gitea's pull request
// API, and a fake Cloister that names the Issue's branch and base. Both
// pushes onCodeDelivery answers (ADR 0011 C5) and the device-run project
// task's (ADR 0008, TestProjectLocalOpensPullRequest) go this way.
//
// Ways it could look right while being wrong, and what rules each out:
//   - opened as someone else (the project reader, a bot, an administrator):
//     the stand-in knows the member's device token, a reader's token and an
//     admin token; every pull request call must bear the member's, and the
//     pull request's author is the member's login;
//   - a second pull request for the same branch: a retried publish of the
//     same head, the rework's push (update) and a later turn's push must
//     all come back with the first one's number, with one POST in all; the
//     stand-in refuses a second open one (409), as Gitea does;
//   - one a person opened by hand is not seen, and the plugin opens
//     another: it is kept, and nothing is posted;
//   - the base or head wrong: Cloister's base here is trunk, not main and
//     not the clone's branch, and the head is the Issue's branch;
//   - the description without the Issue, or with what must not leave the
//     device: it names the Issue's title (from the board, not the task's
//     title) and id and carries the lead's notes, but no Gitea token, its
//     Basic form, the worktree's or the home folder's path;
//   - a refusal swallowed or retried: the site policy's 403 ("Site policy:
//     read-only identity") and a Gitea that drops the connection answer ok
//     (the branch is pushed, and is), with the compare page and Gitea's
//     reason; one POST was tried, no more;
//   - the token sent to another host: a repository whose page is not under
//     the credential's Gitea gets no API call and says why;
//   - on the task panel the pushed task still asks the person to open the
//     pull request, or a failure leaves nothing to open it with: the row is
//     the pull request (打开 PR opens it), or the reason with 开 PR on the
//     compare page, and the engine's report carries the pull request or the
//     reason.

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	alcove "github.com/yiyiSmallti/precinct-dovetail/sdk/alcove-plugin-go"
)

// pullGitea is the stand-in Gitea: org/app, default branch trunk.
type pullGitea struct {
	URL, Bare string
	run       func(cwd string, args ...string) string

	mu     sync.Mutex
	tokens map[string]string // token → login
	pulls  []*standinPull
	// calls are the API requests: method, path and whose token they bore.
	calls []string
	// deny answers POST …/pulls 403 with this message; down drops every API
	// connection.
	deny string
	down bool
}

type standinPull struct {
	Number                         int
	State, Head, Base, Title, Body string
	Author                         string
}

func (g *pullGitea) json(p *standinPull) map[string]any {
	return map[string]any{"number": p.Number, "html_url": fmt.Sprintf("%s/org/app/pulls/%d", g.URL, p.Number), "state": p.State,
		"title": p.Title, "body": p.Body, "user": map[string]any{"login": p.Author},
		"head": map[string]any{"ref": p.Head, "repo": map[string]any{"full_name": "org/app"}}, "base": map[string]any{"ref": p.Base}}
}

func (g *pullGitea) set(fn func()) { g.mu.Lock(); fn(); g.mu.Unlock() }

// posts is how many pull requests were asked to be opened, by whom.
func (g *pullGitea) posts() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	var out []string
	for _, c := range g.calls {
		if strings.HasPrefix(c, "POST ") {
			out = append(out, c)
		}
	}
	return out
}

func (g *pullGitea) pullsOf(head string) []standinPull {
	g.mu.Lock()
	defer g.mu.Unlock()
	var out []standinPull
	for _, p := range g.pulls {
		if p.Head == head {
			out = append(out, *p)
		}
	}
	return out
}

func startPullGitea(t *testing.T, tokens map[string]string) *pullGitea {
	t.Helper()
	gitBin, err := exec.LookPath("git")
	if err != nil {
		t.Skip("no git")
	}
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	dir := t.TempDir()
	g := &pullGitea{tokens: tokens}
	g.run = func(cwd string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.invalid"}, args...)...)
		cmd.Dir = cwd
		cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	root := filepath.Join(dir, "repos")
	g.Bare = filepath.Join(root, "org", "app.git")
	g.run(dir, "init", "-q", "--bare", "-b", "trunk", g.Bare)
	g.run(g.Bare, "config", "http.receivepack", "true")
	seed := filepath.Join(dir, "seed")
	g.run(dir, "init", "-q", "-b", "trunk", seed)
	os.WriteFile(filepath.Join(seed, "greet.go"), []byte("package app\n\nfunc Greet() string { return \"hello\" }\n"), 0o644)
	g.run(seed, "add", "-A")
	g.run(seed, "commit", "-q", "-m", "initial")
	g.run(seed, "push", "-q", g.Bare, "trunk", "trunk:main")

	backend := &cgi.Handler{Path: gitBin, Args: []string{"http-backend"}, InheritEnv: []string{"PATH"},
		Env: []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull}}
	branchExists := func(name string) bool {
		return exec.Command("git", "-C", g.Bare, "rev-parse", "--verify", "-q", "refs/heads/"+name).Run() == nil
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		send := func(code int, v any) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(code)
			json.NewEncoder(w).Encode(v)
		}
		if !strings.HasPrefix(r.URL.Path, "/api/v1/") {
			// git: the member's Basic credentials, as the plugin's git sends them.
			g.mu.Lock()
			ok := false
			for tok, login := range g.tokens {
				ok = ok || r.Header.Get("Authorization") == "Basic "+base64.StdEncoding.EncodeToString([]byte(login+":"+tok))
			}
			g.mu.Unlock()
			if !ok {
				w.Header().Set("WWW-Authenticate", `Basic realm="Gitea"`)
				http.Error(w, "Unauthorized", http.StatusUnauthorized)
				return
			}
			backend.ServeHTTP(w, r)
			return
		}
		g.mu.Lock()
		defer g.mu.Unlock()
		login := g.tokens[strings.TrimPrefix(r.Header.Get("Authorization"), "token ")]
		g.calls = append(g.calls, r.Method+" "+r.URL.Path+" "+login)
		if g.down {
			if hj, ok := w.(http.Hijacker); ok {
				if conn, _, err := hj.Hijack(); err == nil {
					conn.Close()
					return
				}
			}
		}
		if login == "" {
			send(401, map[string]string{"message": "token is required"})
			return
		}
		if r.URL.Path != "/api/v1/repos/org/app/pulls" {
			send(404, map[string]string{"message": "not found"})
			return
		}
		switch r.Method {
		case "GET":
			list := []map[string]any{}
			if page, _ := strconv.Atoi(r.URL.Query().Get("page")); page <= 1 {
				for _, p := range g.pulls {
					if st := r.URL.Query().Get("state"); st == "all" || st == p.State || st == "" && p.State == "open" {
						list = append(list, g.json(p))
					}
				}
			}
			send(200, list)
		case "POST":
			if g.deny != "" {
				send(403, map[string]string{"message": g.deny})
				return
			}
			var b struct{ Head, Base, Title, Body string }
			json.NewDecoder(r.Body).Decode(&b)
			if !branchExists(b.Head) || !branchExists(b.Base) {
				send(404, map[string]string{"message": "branch does not exist"})
				return
			}
			for _, p := range g.pulls {
				if p.State == "open" && p.Head == b.Head && p.Base == b.Base {
					send(409, map[string]string{"message": "pull request already exists for these targets"})
					return
				}
			}
			p := &standinPull{Number: len(g.pulls) + 1, State: "open", Head: b.Head, Base: b.Base, Title: b.Title, Body: b.Body, Author: login}
			g.pulls = append(g.pulls, p)
			send(201, g.json(p))
		default:
			send(405, map[string]string{"message": "method not allowed"})
		}
	}))
	t.Cleanup(srv.Close)
	g.URL = srv.URL
	return g
}

// pullRig is a joined member device whose Gitea credential is the
// stand-in's member token, with the Issues the fake Cloister knows.
type pullRig struct {
	c     *Core
	fc    *fakeCloister
	h     *fakeHost
	d     *fakeDaily
	g     *pullGitea
	clone string
	// webOf overrides an Issue's repository page (default the stand-in's).
	webOf map[string]string
}

const (
	pullMember      = "lisi"
	pullMemberToken = "gitea-device-token-5c1e9a"
	pullReaderToken = "reader-pat-77aa01"
	pullAdminToken  = "admin-token-3b9f02"
	pullIssueTitle  = "让 Greet 说你好"
)

func startPullRig(t *testing.T, issues ...string) *pullRig {
	t.Helper()
	g := startPullGitea(t, map[string]string{pullMemberToken: pullMember, pullReaderToken: "cloister-reader", pullAdminToken: "root"})
	c, fc, h, d := setup(t, Config{Panel: true})
	rig := &pullRig{c: c, fc: fc, h: h, d: d, g: g, webOf: map[string]string{}}
	var hh http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/access/forge-credential" {
			fc.serve(w, r)
			return
		}
		writeJSON(w, 200, map[string]any{"base_url": g.URL, "login": pullMember, "token": pullMemberToken, "kind": "provisioned"})
	})
	fc.handler.Store(&hh)
	fc.with(func() {
		fc.projects = func(w http.ResponseWriter, r *http.Request, p string) bool {
			if p == "/v1/projects/p1/board" {
				var list []map[string]any
				for _, id := range issues {
					list = append(list, map[string]any{"id": id, "kind": "code", "repo": "org/app", "title": pullIssueTitle + "（" + id[len(id)-4:] + "）"})
				}
				writeJSON(w, 200, map[string]any{"issues": list})
				return true
			}
			for _, id := range issues {
				if p == "/v1/projects/p1/issues/"+id+"/branch" {
					web := g.URL + "/org/app"
					if x := rig.webOf[id]; x != "" {
						web = x
					}
					writeJSON(w, 200, map[string]any{"branch": "issue-" + id, "base": "trunk",
						"repo": map[string]any{"owner": "org", "name": "app", "clone_url": g.URL + "/org/app.git", "web_url": web}})
					return true
				}
			}
			return false
		}
	})
	joinByInvite(t, c, fc)
	eventually(t, "the member's Gitea credential", func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.st.DeviceState == "approved" && c.st.Forge != nil && c.st.Forge.Token == pullMemberToken
	})
	// The member's clone, the repository workspace.
	rig.clone = filepath.Join(t.TempDir(), "app")
	g.run(filepath.Dir(rig.clone), "-c", "http.extraHeader=Authorization: Basic "+base64.StdEncoding.EncodeToString([]byte(pullMember+":"+pullMemberToken)),
		"clone", "-q", g.URL+"/org/app.git", rig.clone)
	c.mu.Lock()
	c.st.RepoWorkspaces = map[string]*RepoWS{"ws_app": {AlcoveID: "ws_app", Repo: "org/app", Name: "app", Dir: rig.clone}}
	c.mu.Unlock()
	return rig
}

// worktree is a worktree of the clone on a branch of its own, from trunk,
// with one commit: its folder and head.
func (r *pullRig) worktree(t *testing.T, name, text string) (string, string) {
	t.Helper()
	wt := filepath.Join(filepath.Dir(r.clone), "worktrees", name)
	r.g.run(r.clone, "worktree", "add", "-q", "-b", "alcove/"+name, wt, "origin/trunk")
	return wt, r.commit(t, wt, text)
}

func (r *pullRig) commit(t *testing.T, wt, text string) string {
	t.Helper()
	os.WriteFile(filepath.Join(wt, "greet.go"), []byte("package app\n\nfunc Greet() string { return \""+text+"\" }\n"), 0o644)
	r.g.run(wt, "commit", "-q", "-am", text)
	return r.g.run(wt, "rev-parse", "HEAD")
}

func (r *pullRig) publish(t *testing.T, issue, wt, head, body string, update bool) (alcove.PublishResult, string) {
	t.Helper()
	out, err := r.c.CodeDelivery(context.Background(), alcove.CodeDelivery{Op: "publish", WorkspaceID: "ws_app", Worktree: wt, Branch: "alcove/x",
		Head: head, Update: update, Title: "the task's own title", Body: body, Project: alcove.CodeDeliveryProject{ProjectID: "p1", IssueID: issue, Generation: 1, Repo: "org/app"}})
	if err != nil {
		t.Fatalf("publish %s: %v", issue, err)
	}
	res, ok := out.(alcove.PublishResult)
	if !ok {
		t.Fatalf("publish answered %T", out)
	}
	b, _ := json.Marshal(res)
	return res, string(b)
}

func TestCodeDeliveryOpensPullRequest(t *testing.T) {
	const i1, i2, i3, i4, i5 = "0b9c6a7e-0000-4000-8000-0000000000a1", "0b9c6a7e-0000-4000-8000-0000000000a2", "0b9c6a7e-0000-4000-8000-0000000000a3",
		"0b9c6a7e-0000-4000-8000-0000000000a4", "0b9c6a7e-0000-4000-8000-0000000000a5"
	r := startPullRig(t, i1, i2, i3, i4, i5)
	g := r.g
	home, _ := os.UserHomeDir()

	// The first push opens the pull request, as the member, into Cloister's base.
	wt, head1 := r.worktree(t, "one", "你好")
	notes := "改了什么：Greet 返回「你好」\n证据：go test ./... 通过（" + wt + "/greet.go）\n笔记在 " + filepath.Join(home, "notes.txt") +
		"\n别带出去的：" + pullMemberToken + " " + base64.StdEncoding.EncodeToString([]byte(pullMember+":"+pullMemberToken))
	res, raw := r.publish(t, i1, wt, head1, notes, false)
	want := g.URL + "/org/app/pulls/1"
	if !res.OK || res.Number != 1 || res.URL != want || res.RemoteBranch != "issue-"+i1 || res.Head != head1 || res.Detail != "" {
		t.Fatalf("first publish: %s, want PR 1 at %s", raw, want)
	}
	if got := g.run(g.Bare, "rev-parse", "refs/heads/issue-"+i1); got != head1 {
		t.Fatalf("issue-%s is %s, want %s", i1, got, head1)
	}
	prs := g.pullsOf("issue-" + i1)
	if len(prs) != 1 || prs[0].Author != pullMember || prs[0].Base != "trunk" || prs[0].Title != pullIssueTitle+"（00a1）" {
		t.Fatalf("pull requests of the branch: %+v", prs)
	}
	body := prs[0].Body
	for _, s := range []string{"Issue " + i1, pullIssueTitle + "（00a1）", "Greet 返回「你好」", "（greet.go）", "~/notes.txt"} {
		if !strings.Contains(body, s) {
			t.Fatalf("the description lacks %q:\n%s", s, body)
		}
	}
	noLeakPull(t, "the description", body, wt, home)
	for _, call := range g.posts() {
		if !strings.HasSuffix(call, " "+pullMember) {
			t.Fatalf("a pull request call bore another identity: %s", call)
		}
	}

	// A retry of the same push and the rework's push keep the one pull request.
	if res, raw = r.publish(t, i1, wt, head1, notes, false); !res.OK || res.Number != 1 || res.URL != want {
		t.Fatalf("retried publish: %s", raw)
	}
	head2 := r.commit(t, wt, "你好，世界")
	if res, raw = r.publish(t, i1, wt, head2, "", true); !res.OK || res.Number != 1 || res.URL != want || res.Head != head2 {
		t.Fatalf("rework publish: %s", raw)
	}
	if prs := g.pullsOf("issue-" + i1); len(prs) != 1 || len(g.posts()) != 1 {
		t.Fatalf("after the retry and the rework: pull requests %+v, posts %v", prs, g.posts())
	}

	// One the member opened by hand before is the one kept.
	wt2, head := r.worktree(t, "two", "嗨")
	g.run(wt2, "-c", "http.extraHeader=Authorization: Basic "+base64.StdEncoding.EncodeToString([]byte(pullMember+":"+pullMemberToken)),
		"push", "-q", g.URL+"/org/app.git", head+":refs/heads/issue-"+i2)
	g.set(func() {
		g.pulls = append(g.pulls, &standinPull{Number: len(g.pulls) + 1, State: "open", Head: "issue-" + i2, Base: "trunk", Title: "手开的", Author: pullMember})
	})
	if res, raw = r.publish(t, i2, wt2, head, "", false); !res.OK || res.Number != 2 || len(g.posts()) != 1 {
		t.Fatalf("publish with one opened by hand: %s; posts %v", raw, g.posts())
	}

	// The site policy refuses it: the branch is pushed, the answer says so,
	// in Gitea's words, with the compare page; one try.
	g.set(func() { g.deny = "Site policy: read-only identity" })
	wt3, head := r.worktree(t, "three", "哈喽")
	start := time.Now()
	res, raw = r.publish(t, i3, wt3, head, "", false)
	compare := g.URL + "/org/app/compare/trunk...issue-" + i3
	if !res.OK || res.Number != 0 || res.URL != compare || !strings.Contains(res.Detail, "HTTP 403") || !strings.Contains(res.Detail, "Site policy: read-only identity") {
		t.Fatalf("publish refused by the site policy: %s", raw)
	}
	if got := g.run(g.Bare, "rev-parse", "refs/heads/issue-"+i3); got != head || len(g.pullsOf("issue-"+i3)) != 0 || len(g.posts()) != 2 {
		t.Fatalf("refused: branch at %s (want %s), pull requests %+v, posts %v", got, head, g.pullsOf("issue-"+i3), g.posts())
	}
	noLeakPull(t, "the answer", raw, wt3, home)

	// Gitea's API drops the connection: the same, at once.
	g.set(func() { g.deny, g.down = "", true })
	wt4, head := r.worktree(t, "four", "早")
	res, raw = r.publish(t, i4, wt4, head, "", false)
	if !res.OK || res.Number != 0 || !strings.HasSuffix(res.URL, "/compare/trunk...issue-"+i4) || !strings.Contains(res.Detail, "连不上 Gitea") || time.Since(start) > 40*time.Second {
		t.Fatalf("publish while the API is down: %s after %s", raw, time.Since(start))
	}
	noLeakPull(t, "the answer", raw, wt4, home)
	g.set(func() { g.down = false })

	// A repository page on another host: no API call, and why.
	r.webOf[i5] = "https://elsewhere.example/org/app"
	g.mu.Lock()
	calls := len(g.calls)
	g.mu.Unlock()
	wt5, head := r.worktree(t, "five", "晚")
	res, raw = r.publish(t, i5, wt5, head, "", false)
	g.mu.Lock()
	after := len(g.calls)
	g.mu.Unlock()
	if !res.OK || res.Number != 0 || !strings.Contains(res.Detail, "凭据不发往别处") || after != calls {
		t.Fatalf("publish of a repository elsewhere: %s; %d API calls", raw, after-calls)
	}
	r.h.mu.Lock()
	logs := strings.Join(r.h.logs, "\n")
	r.h.mu.Unlock()
	noLeakPull(t, "the log", logs, "", "")
}

// TestProjectLocalOpensPullRequest: a device-run project task's push
// (ADR 0008) opens the pull request the same way; the task panel shows it,
// and the engine's report carries it, or the reason and the compare page.
func TestProjectLocalOpensPullRequest(t *testing.T) {
	const i1, i2 = "0b9c6a7e-0000-4000-8000-0000000000b1", "0b9c6a7e-0000-4000-8000-0000000000b2"
	r := startPullRig(t, i1, i2)
	g, c, h := r.g, r.c, r.h
	run := func(id, issue, report string) *ProjectLocal {
		t.Helper()
		wt := filepath.Join(filepath.Dir(r.clone), "worktrees", id)
		if _, err := os.Stat(wt); err != nil {
			g.run(r.clone, "worktree", "add", "-q", "-b", "alcove/"+id, wt, "origin/trunk")
		}
		os.WriteFile(filepath.Join(wt, "greet.go"), []byte("package app\n\nfunc Greet() string { return \""+report+"\" }\n"), 0o644)
		c.mu.Lock()
		task := c.st.ProjectLocal[id]
		if task == nil {
			task = &ProjectLocal{TaskID: id, TicketID: "tk_" + id, Title: "the launch's title", Executor: "codex", ProjectID: "p1", IssueID: issue,
				Generation: 1, Repo: "org/app", Workspace: "ws_app", Worktree: wt}
			if c.st.ProjectLocal == nil {
				c.st.ProjectLocal = map[string]*ProjectLocal{}
			}
			c.st.ProjectLocal[id] = task
		}
		task.State, task.Report = "pushing", report
		task.Turns++
		c.mu.Unlock()
		c.pushProjectLocal(id)
		return task
	}
	event := func(id string) map[string]any {
		var ev map[string]any
		eventually(t, "the report "+id, func() bool {
			r.d.mu.Lock()
			defer r.d.mu.Unlock()
			for _, u := range r.d.localEvents {
				if e, _ := u["event"].(map[string]any); e["id"] == id {
					ev = e
				}
			}
			return ev != nil
		})
		return ev
	}
	row := func(id string, ok func(alcove.PanelTask) bool) alcove.PanelTask {
		var out alcove.PanelTask
		eventually(t, "the delivery row of "+id, func() bool {
			h.mu.Lock()
			defer h.mu.Unlock()
			out = h.tasks[deliverPrefix+id]
			return ok(out)
		})
		return out
	}

	task := run("as_1", i1, "首页标题改好了")
	want := g.URL + "/org/app/pulls/1"
	if task.State != "pushed" || task.PRURL != want || task.PRNumber != 1 || task.PRErr != "" {
		t.Fatalf("pushed task: %+v", task)
	}
	ev := event("as_1:r1")
	del, _ := ev["deliverable"].(map[string]any)
	if ev["text"] != "首页标题改好了" || del["url"] != want || fmt.Sprint(del["pr"]) != "1" || del["branch"] != "issue-"+i1 {
		t.Fatalf("report: %v", ev)
	}
	prs := g.pullsOf("issue-" + i1)
	if len(prs) != 1 || prs[0].Author != pullMember || prs[0].Base != "trunk" || !strings.Contains(prs[0].Body, "首页标题改好了") || !strings.Contains(prs[0].Body, "Issue "+i1) {
		t.Fatalf("pull requests: %+v", prs)
	}
	got := row("as_1", func(p alcove.PanelTask) bool { return p.State == "done" })
	if !strings.HasPrefix(got.Title, "已开 PR") || got.Deliverable == nil || got.Deliverable.URL != want || len(got.Actions) != 1 || got.Actions[0].ID != "open_pr" {
		t.Fatalf("row of the opened pull request: %+v", got)
	}
	if ok, why := c.PanelTaskEdit(deliverPrefix+"as_1", map[string]any{"action": "open_pr"}); !ok {
		t.Fatalf("open the pull request: %s", why)
	}
	h.mu.Lock()
	opened := h.opened[len(h.opened)-1]
	h.mu.Unlock()
	if opened != want {
		t.Fatalf("opened %s, want the pull request", opened)
	}
	// The next turn's push keeps it.
	run("as_1", i1, "副标题也改了")
	if ev := event("as_1:r2"); fmt.Sprint(ev["deliverable"].(map[string]any)["pr"]) != "1" || len(g.posts()) != 1 {
		t.Fatalf("second turn: %v; posts %v", ev, g.posts())
	}

	// Refused: the branch stands, the row says why and opens the compare page.
	g.set(func() { g.deny = "Site policy: read-only identity" })
	task = run("as_2", i2, "改好了")
	compare := g.URL + "/org/app/compare/trunk...issue-" + i2
	if task.State != "pushed" || task.PRURL != "" || !strings.Contains(task.PRErr, "Site policy: read-only identity") {
		t.Fatalf("refused task: %+v", task)
	}
	ev = event("as_2:r1")
	del, _ = ev["deliverable"].(map[string]any)
	if text, _ := ev["text"].(string); del["url"] != compare || del["pr"] != nil || !strings.Contains(text, "Site policy: read-only identity") || !strings.Contains(text, compare) {
		t.Fatalf("refused report: %v", ev)
	}
	got = row("as_2", func(p alcove.PanelTask) bool { return p.State == "waiting" })
	if !strings.Contains(got.Detail, "Site policy: read-only identity") || got.Deliverable == nil || got.Deliverable.URL != compare || got.Actions[0].ID != "open_pr" {
		t.Fatalf("row of the refused pull request: %+v", got)
	}
	if ok, why := c.PanelTaskEdit(deliverPrefix+"as_2", map[string]any{"action": "open_pr"}); !ok {
		t.Fatalf("open the compare page: %s", why)
	}
	h.mu.Lock()
	opened = h.opened[len(h.opened)-1]
	h.mu.Unlock()
	if opened != compare || len(g.posts()) != 2 {
		t.Fatalf("opened %s, posts %v", opened, g.posts())
	}
}

// noLeakPull fails when s holds the member's Gitea token or its Basic form,
// or one of the paths.
func noLeakPull(t *testing.T, what, s string, paths ...string) {
	t.Helper()
	for _, x := range []string{pullMemberToken, base64.StdEncoding.EncodeToString([]byte(pullMember + ":" + pullMemberToken))} {
		if strings.Contains(s, x) {
			t.Fatalf("%s holds the member's credential:\n%s", what, s)
		}
	}
	for _, p := range paths {
		if p != "" && strings.Contains(s, p) {
			t.Fatalf("%s holds the path %s:\n%s", what, p, s)
		}
	}
}

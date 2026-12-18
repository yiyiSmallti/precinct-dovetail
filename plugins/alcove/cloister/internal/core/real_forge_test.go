package core

// TestRealForge binds the Gitea account a member already has (Cloister API
// 1.16.0) from the settings page against a real Cloister whose fake Gitea
// keeps accounts and an OAuth app (e2e/serve.ts with CLOISTER_E2E_FORGE=1),
// then pushes to the organisation's repository with what the device got.
// e2e/d4-org-plugin.sh runs it.
//
// The member joins with an invite, so Cloister would make them a Gitea
// account, but Gitea already has one by their name that is theirs: Cloister
// never takes an account over by its name, so the member binds it.
//
// Ways it could look right while being wrong, and what rules each out:
//   - the account taken over by name (Cloister resetting its password) →
//     its password is the same at the end, no token was made on it and
//     Cloister never called the admin password API;
//   - the page saying nothing, so the member is stuck without an admin →
//     it says why and offers both ways out before anything is clicked;
//   - a binding that needs a restart or another click to take effect → the
//     device gets the credential by itself after the browser confirms
//     (forge.updated);
//   - a credential that only looks right → it is used for a real git push,
//     through the same git environment the plugin's pushes use, and the
//     fake Gitea says the push carried an OAuth token;
//   - an OAuth token that runs out under a long session → one about to
//     expire is replaced before git gets it;
//   - the credential left behind after leaving → the state has none.

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestRealForge(t *testing.T) {
	access, bot, admin, user := os.Getenv("CLOISTER_E2E_ACCESS"), os.Getenv("CLOISTER_E2E_BOT"), os.Getenv("CLOISTER_E2E_ADMIN"), os.Getenv("CLOISTER_E2E_USER")
	gitea, repo := os.Getenv("CLOISTER_E2E_GITEA"), os.Getenv("CLOISTER_E2E_REPO")
	if access == "" {
		t.Skip("CLOISTER_E2E_ACCESS not set")
	}
	if os.Getenv("CLOISTER_E2E_FORGE") != "1" || gitea == "" {
		t.Skip("CLOISTER_E2E_FORGE not set: a Cloister without Gitea account binding")
	}
	slow := func(what string, cond func() bool) {
		t.Helper()
		for end := time.Now().Add(30 * time.Second); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
			if cond() {
				return
			}
		}
		t.Fatalf("timed out waiting for %s", what)
	}
	ctl := func(method, path string, body, out any) int {
		t.Helper()
		b, _ := json.Marshal(body)
		req, _ := http.NewRequest(method, gitea+path, bytes.NewReader(b))
		req.Header.Set("Content-Type", "application/json")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		if out != nil {
			json.NewDecoder(res.Body).Decode(out)
		}
		return res.StatusCode
	}
	type account struct {
		Login    string   `json:"login"`
		Password string   `json:"password"`
		Tokens   []string `json:"tokens"`
	}
	accounts := func() (map[string]account, int) {
		var v struct {
			Accounts       []account `json:"accounts"`
			PasswordResets []any     `json:"password_resets"`
		}
		ctl("GET", "/_e2e/accounts", nil, &v)
		m := map[string]account{}
		for _, a := range v.Accounts {
			m[a.Login] = a
		}
		return m, len(v.PasswordResets)
	}

	// The member's own account, made in Gitea before.
	var mine struct {
		Login    string `json:"login"`
		Password string `json:"password"`
	}
	if st := ctl("POST", "/_e2e/accounts", map[string]any{"login": user}, &mine); st != 201 {
		t.Fatalf("make the member's Gitea account: %d", st)
	}

	var openedMu sync.Mutex
	var opened []string
	h := newFakeHost()
	dir := t.TempDir()
	cfg := Config{DataDir: filepath.Join(dir, "cloister"), LinkFile: filepath.Join(dir, "bot-org", "org-link.json"), Version: "e2e",
		Server: access, BotURL: bot, PendingPoll: 200 * time.Millisecond, LinkPoll: 100 * time.Millisecond, ForgeRetry: 200 * time.Millisecond,
		OpenURL: func(u string) error { openedMu.Lock(); opened = append(opened, u); openedMu.Unlock(); return nil }}
	startFakeDaily(t, cfg.LinkFile, h)
	c, err := New(cfg, h)
	if err != nil {
		t.Fatal(err)
	}
	c.Start()
	t.Cleanup(c.Close)
	ctx := context.Background()
	page := func() string { b, _ := json.Marshal(c.Page()); return string(b) }

	forgeInviteJoin(t, c, access, admin, user)
	slow("connected", func() bool { return strings.Contains(c.Status(), "已连接") })

	// Gitea has the member's name: the page says so and offers both ways.
	slow("the binding offer", func() bool { return strings.Contains(c.Status(), "Gitea 上已经有和你同名的账号") })
	if p := page(); !strings.Contains(p, `"forge_bind"`) || !strings.Contains(p, `"forge_create"`) || !strings.Contains(p, "用我的 Gitea 账号授权") {
		t.Fatalf("the settings page offers no way out: %s", p)
	}
	c.mu.Lock()
	if c.st.Forge != nil {
		t.Errorf("a credential before binding: %+v", c.st.Forge.Login)
	}
	c.mu.Unlock()
	t.Logf("before binding: %s", c.Status())

	// The member clicks; the plugin opens Gitea's authorization page.
	if err := c.UIAction(ctx, SettingsID, "forge_bind", nil); err != nil {
		t.Fatal(err)
	}
	openedMu.Lock()
	var authorize string
	if len(opened) > 0 {
		authorize = opened[len(opened)-1]
	}
	openedMu.Unlock()
	if !strings.HasPrefix(authorize, gitea+"/login/oauth/authorize?") || !strings.Contains(c.Status(), "授权页已在浏览器打开") || !strings.Contains(page(), `"forge_bind_open"`) {
		t.Fatalf("opened %q; status %s", authorize, c.Status())
	}

	// The member's browser: signed in to Gitea, it authorizes, comes back
	// through the board's callback to Cloister's page and confirms there.
	if st := ctl("POST", "/_e2e/browser", map[string]any{"login": user}, nil); st != 200 {
		t.Fatalf("sign the browser in: %d", st)
	}
	browser := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	next := authorize
	var html, at string
	for i := 0; i < 5; i++ {
		res, err := browser.Get(next)
		if err != nil {
			t.Fatal(err)
		}
		var b bytes.Buffer
		b.ReadFrom(res.Body)
		res.Body.Close()
		if res.StatusCode == http.StatusFound {
			next = res.Header.Get("Location")
			continue
		}
		html, at = b.String(), next
		if res.StatusCode != 200 {
			t.Fatalf("%s: %d %s", next, res.StatusCode, html)
		}
		break
	}
	m := regexp.MustCompile(`name="confirm" value="([^"]+)"`).FindStringSubmatch(html)
	if m == nil || !strings.Contains(html, "<b>"+user+"</b>") || !strings.HasPrefix(at, access+"/v1/access/forge/callback?") {
		t.Fatalf("no confirmation page at %s: %s", at, html)
	}
	confirmAt, _ := url.Parse(at)
	confirmAt, _ = confirmAt.Parse("confirm")
	res, err := http.PostForm(confirmAt.String(), url.Values{"confirm": {m[1]}, "answer": {"yes"}})
	if err != nil {
		t.Fatal(err)
	}
	var done bytes.Buffer
	done.ReadFrom(res.Body)
	res.Body.Close()
	if res.StatusCode != 200 || !strings.Contains(done.String(), "已绑定") {
		t.Fatalf("confirm: %d %s", res.StatusCode, done.String())
	}

	// Nothing more to click: forge.updated has the device ask again.
	slow("the OAuth credential", func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.st.Forge != nil && c.st.Forge.Kind == "oauth" && c.st.Forge.Login == user && c.forgeNeed == nil
	})
	if s := c.Status(); !strings.Contains(s, "Gitea 账号："+user) || strings.Contains(s, "授权页") {
		t.Fatalf("status after binding: %s", s)
	}
	if p := page(); strings.Contains(p, `"forge_bind"`) || strings.Contains(p, `"forge_create"`) {
		t.Fatalf("the page still offers binding: %s", p)
	}
	t.Logf("bound: %s", c.Status())

	// A person grants write permission in Gitea (the site's policy); the
	// member pushes a branch with the git environment the plugin uses.
	if st := ctl("POST", "/_e2e/collaborators", map[string]any{"login": user, "write": true}, nil); st != 200 {
		t.Fatalf("grant write: %d", st)
	}
	remote := strings.TrimRight(gitea, "/") + "/" + repo + ".git"
	work := filepath.Join(dir, "work")
	gitEnv := append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0",
		"GIT_AUTHOR_NAME=e2e", "GIT_AUTHOR_EMAIL=e2e@example.invalid", "GIT_COMMITTER_NAME=e2e", "GIT_COMMITTER_EMAIL=e2e@example.invalid")
	git := func(env []string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir, cmd.Env = work, append(append([]string{}, gitEnv...), env...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	clone := exec.Command("git", "clone", "-q", remote, work)
	clone.Env = gitEnv
	if out, err := clone.CombinedOutput(); err != nil {
		t.Fatalf("clone: %v %s", err, out)
	}
	os.WriteFile(filepath.Join(work, "bound.txt"), []byte("pushed with a bound account\n"), 0o644)
	git(nil, "add", ".")
	git(nil, "commit", "-q", "-m", "a change from a bound account")
	git(c.forgeGitEnv(ctx, remote), "push", "-q", "origin", "HEAD:refs/heads/"+user+"/bound")
	var state struct {
		Branches map[string]string `json:"branches"`
		Requests []struct {
			Path, User, By string
			Status         int
		} `json:"requests"`
	}
	ctl("GET", "/_e2e/state", nil, &state)
	var last struct {
		Path, User, By string
		Status         int
	}
	for _, r := range state.Requests {
		if strings.Contains(r.Path, "git-receive-pack") {
			last = r
		}
	}
	if state.Branches[user+"/bound"] == "" || last.By != "oauth" || last.User != user || last.Status != 200 {
		t.Fatalf("push: branches %v, last receive-pack %+v", state.Branches, last)
	}

	// The account is the member's as it was.
	acc, resets := accounts()
	if acc[user].Password != mine.Password || len(acc[user].Tokens) != 0 || resets != 0 {
		t.Fatalf("the member's account was touched: same password %v, tokens %v, password resets %d", acc[user].Password == mine.Password, acc[user].Tokens, resets)
	}

	// An OAuth token about to run out is replaced before git gets it.
	c.mu.Lock()
	old := c.st.Forge.Token
	c.st.Forge.ExpiresAt = time.Now().Add(time.Minute)
	c.mu.Unlock()
	env := strings.Join(c.forgeGitEnv(ctx, remote), "\n")
	c.mu.Lock()
	renewed, until := c.st.Forge.Token, c.st.Forge.ExpiresAt
	c.mu.Unlock()
	if renewed == old || time.Until(until) < 30*time.Minute || !strings.Contains(env, "Authorization: Basic ") {
		t.Fatalf("not renewed: same token %v, expires %v", renewed == old, until)
	}

	// Leaving forgets it.
	if err := c.UIAction(ctx, SettingsID, "leave", nil); err != nil {
		t.Fatal(err)
	}
	c.mu.Lock()
	left := c.st.Forge == nil && c.forgeNeed == nil && c.forgeBind == nil
	c.mu.Unlock()
	if !left {
		t.Fatal("the Gitea credential outlived leaving")
	}
}

// forgeInviteJoin joins with an invite the administrator made for user, the
// way members get a Gitea account from Cloister (API 1.15.0), and approves
// the device.
func forgeInviteJoin(t *testing.T, c *Core, access, admin, user string) {
	t.Helper()
	call := func(method, path string, body, out any) int {
		t.Helper()
		req, _ := http.NewRequest(method, access+path, nil)
		if body != nil {
			b, _ := json.Marshal(body)
			req, _ = http.NewRequest(method, access+path, bytes.NewReader(b))
			req.Header.Set("Content-Type", "application/json")
		}
		req.Header.Set("Authorization", "Bearer "+admin)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		if out != nil {
			json.NewDecoder(res.Body).Decode(out)
		}
		return res.StatusCode
	}
	var inv struct {
		Code string `json:"code"`
	}
	if st := call("POST", "/v1/admin/invites", map[string]any{"org_user_id": user, "display_name": "邀请成员"}, &inv); st != 201 || inv.Code == "" {
		t.Fatalf("make an invite: %d", st)
	}
	vals, _ := json.Marshal(map[string]any{"values": map[string]any{"server_url": c.cfg.Server, "device_name": "测试机", "invite_code": inv.Code}})
	if err := c.UIAction(context.Background(), SettingsID, "join_invite", vals); err != nil {
		t.Fatalf("join with the invite: %v", err)
	}
	c.mu.Lock()
	dev := c.st.DeviceID
	c.mu.Unlock()
	if st := call("POST", "/v1/admin/devices/"+dev+"/approve", nil, nil); st != 200 {
		t.Fatalf("approve: %d", st)
	}
}

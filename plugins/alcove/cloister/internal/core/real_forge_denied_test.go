package core

// TestRealForgeWriteDenied: a Gitea whose site policy lets only listed
// accounts write (xjrckj's XJR_HUMAN_WRITE_UIDS) refuses the account
// Cloister made for the member, so the device can get no token (403
// forge_write_denied, Cloister API 1.16.0). Against a real Cloister whose
// fake Gitea keeps such a list (e2e/serve.ts with CLOISTER_E2E_FORGE=1).
// e2e/d4-org-plugin.sh runs it.
//
// Ways it could look right while being wrong, and what rules each out:
//   - the page silent or offering buttons that cannot help → it says the site
//     does not let the account write and who can change that, with no
//     binding buttons, and holds no credential;
//   - a device stuck until restarted once the site lists the account → it
//     asks again by itself and gets the token;
//   - a token that only looks right → it is used for a real git push.

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestRealForgeWriteDenied(t *testing.T) {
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
		ID       int      `json:"id"`
		Login    string   `json:"login"`
		Password string   `json:"password"`
		Tokens   []string `json:"tokens"`
	}
	accounts := func() ([]account, int) {
		var v struct {
			Accounts       []account `json:"accounts"`
			PasswordResets []any     `json:"password_resets"`
		}
		ctl("GET", "/_e2e/accounts", nil, &v)
		return v.Accounts, len(v.PasswordResets)
	}

	// Gitea has an account by the name of the member, who joins with an
	// invite; it is not theirs, so they ask Cloister for one of their own.
	// The site lets nobody write.
	var other struct {
		Password string `json:"password"`
	}
	if st := ctl("POST", "/_e2e/accounts", map[string]any{"login": user}, &other); st != 201 {
		t.Fatalf("make the other account: %d", st)
	}
	if st := ctl("POST", "/_e2e/human-write", map[string]any{"uids": []int{}}, nil); st != 200 {
		t.Skip("fake Gitea without a human-write list: a Cloister before forge_write_denied")
	}
	t.Cleanup(func() { ctl("POST", "/_e2e/human-write", map[string]any{"uids": nil}, nil) })

	h := newFakeHost()
	dir := t.TempDir()
	cfg := Config{DataDir: filepath.Join(dir, "cloister"), LinkFile: filepath.Join(dir, "bot-org", "org-link.json"), Version: "e2e",
		Server: access, BotURL: bot, PendingPoll: 200 * time.Millisecond, LinkPoll: 100 * time.Millisecond,
		ForgeRetry: 200 * time.Millisecond, ForgeIdleRetry: 300 * time.Millisecond, OpenURL: func(string) error { return nil }}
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
	slow("the binding offer", func() bool { return strings.Contains(c.Status(), "Gitea 上已经有和你同名的账号") })
	if err := c.UIAction(ctx, SettingsID, "forge_create", nil); err != nil {
		t.Fatal(err)
	}

	// Cloister makes the account; Gitea will not let it make a token.
	slow("the write-denied notice", func() bool { return strings.Contains(c.Status(), "站点不让你的 Gitea 账号写入") })
	var mine account
	accs, _ := accounts()
	for _, a := range accs {
		if strings.HasPrefix(a.Login, user+"_") {
			mine = a
		}
	}
	s, p := c.Status(), page()
	c.mu.Lock()
	held := c.st.Forge
	c.mu.Unlock()
	if mine.ID == 0 || !strings.Contains(s, "XJR_HUMAN_WRITE_UIDS") || !strings.Contains(s, "uid "+strconv.Itoa(mine.ID)) ||
		strings.Contains(p, `"forge_bind"`) || strings.Contains(p, `"forge_create"`) || held != nil {
		t.Fatalf("account %+v; status %s; page %s; credential %v", mine, s, p, held != nil)
	}
	t.Logf("denied: %s", s)

	// A site administrator lists the account; the device gets its token by
	// itself and pushes once a person gives write permission.
	if st := ctl("POST", "/_e2e/human-write", map[string]any{"uids": []int{1, mine.ID}}, nil); st != 200 {
		t.Fatalf("list the account: %d", st)
	}
	slow("the token", func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.st.Forge != nil && c.st.Forge.Login == mine.Login && c.st.Forge.Kind == "provisioned" && c.forgeNeed == nil
	})
	if s := c.Status(); !strings.Contains(s, "Gitea 账号："+mine.Login) || strings.Contains(s, "站点不让") {
		t.Fatalf("status after listing: %s", s)
	}
	if st := ctl("POST", "/_e2e/collaborators", map[string]any{"login": mine.Login, "write": true}, nil); st != 200 {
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
	os.WriteFile(filepath.Join(work, "listed.txt"), []byte("pushed once the site listed the account\n"), 0o644)
	git(nil, "add", ".")
	git(nil, "commit", "-q", "-m", "a change from a listed account")
	git(c.forgeGitEnv(ctx, remote), "push", "-q", "origin", "HEAD:refs/heads/"+mine.Login+"/listed")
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
	if state.Branches[mine.Login+"/listed"] == "" || last.By != "token" || last.User != mine.Login || last.Status != 200 {
		t.Fatalf("push: branches %v, last receive-pack %+v", state.Branches, last)
	}

	// The account by the member's name, which is not theirs, was never touched.
	accs, resets := accounts()
	for _, a := range accs {
		if a.Login == user && (a.Password != other.Password || len(a.Tokens) != 0) {
			t.Fatalf("the other account was touched: tokens %v", a.Tokens)
		}
	}
	if resets != 0 {
		t.Fatalf("password resets: %d", resets)
	}
}

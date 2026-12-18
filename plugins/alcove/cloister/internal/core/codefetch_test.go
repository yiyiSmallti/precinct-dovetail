package core

// onCodeDelivery op fetch against a real git smart-HTTP server (git
// http-backend) that, like the organisation's Gitea for a private
// repository, answers 401 to any request without the member's Basic
// credentials. Alcove asks for the fetch before a coding task's worktree
// starts from origin's default branch, because its own git has no
// credential for that Gitea.
//
// Ways the op can be wrong, and what here rules each out:
//   - git runs without the member's token (or with it only for some of the
//     three commands): the server refuses anonymous requests, the answer
//     must be ok, and every request the server took must bear the token;
//   - it names the wrong default branch (assumes main, or the clone's own
//     branch): the server's HEAD is trunk and the clone tracks feature;
//   - the default branch is never fetched into a single-branch clone, or not
//     fetched at all: trunk moves on the server after the clone, and the
//     answer and refs/remotes/origin/trunk must both be the new commit;
//   - the token lands in .git/config (git config http.extraHeader), in the
//     answer or in a log line: none of them may hold it or its Basic form;
//   - a missing credential prompts or hangs: without the token the fetch
//     must come back not ok, with a reason, in seconds;
//   - it fetches for anyone who asks: an unknown workspace, a folder that is
//     not the workspace's repository, and a device that is not an approved
//     member are refused before git runs (the server sees nothing);
//   - a folder named through a symbolic link (macOS /tmp is one; Alcove
//     names the repository by git's top level) is refused as a mismatch.

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yiyiSmallti/precinct-dovetail/plugins/alcove/cloister/internal/cloister"
	alcove "github.com/yiyiSmallti/precinct-dovetail/sdk/alcove-plugin-go"
)

func TestCodeFetch(t *testing.T) {
	gitBin, err := exec.LookPath("git")
	if err != nil {
		t.Skip("no git")
	}
	// The member's own git configuration (credential helpers, url rewrites)
	// stays out: the token must come from the plugin.
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_ASKPASS", "")
	t.Setenv("SSH_ASKPASS", "")
	dir := t.TempDir()
	run := func(cwd string, args ...string) string {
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

	// The organisation's Gitea: org/app, default branch trunk, and a branch feature.
	root := filepath.Join(dir, "repos")
	bare := filepath.Join(root, "org", "app.git")
	run(dir, "init", "-q", "--bare", "-b", "trunk", bare)
	seed := filepath.Join(dir, "seed")
	run(dir, "init", "-q", "-b", "trunk", seed)
	os.WriteFile(filepath.Join(seed, "a.txt"), []byte("one\n"), 0o644)
	run(seed, "add", "-A")
	run(seed, "commit", "-q", "-m", "one")
	run(seed, "push", "-q", bare, "trunk", "trunk:feature")

	const login, token = "zhangsan", "gitea-device-token-7f3a"
	basic := base64.StdEncoding.EncodeToString([]byte(login + ":" + token))
	var mu sync.Mutex
	var anonymous, member int
	backend := &cgi.Handler{Path: gitBin, Args: []string{"http-backend"}, InheritEnv: []string{"PATH"},
		Env: []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Header.Get("Authorization") != "Basic "+basic {
			anonymous++
			w.Header().Set("WWW-Authenticate", `Basic realm="Gitea"`)
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}
		member++
		backend.ServeHTTP(w, r)
	}))
	defer srv.Close()
	seen := func() (int, int) { mu.Lock(); defer mu.Unlock(); return anonymous, member }
	remote := srv.URL + "/org/app.git"

	// The member's clone, single-branch on feature; the token for cloning is
	// given for that one command only.
	clone := filepath.Join(dir, "clone")
	run(dir, "-c", "http.extraHeader=Authorization: Basic "+basic, "clone", "-q", "--single-branch", "-b", "feature", remote, clone)
	// trunk moves on after the clone.
	os.WriteFile(filepath.Join(seed, "a.txt"), []byte("two\n"), 0o644)
	run(seed, "commit", "-q", "-am", "two")
	run(seed, "push", "-q", bare, "trunk")
	trunk := run(bare, "rev-parse", "refs/heads/trunk")
	link := filepath.Join(dir, "link")
	if err := os.Symlink(clone, link); err != nil {
		t.Fatal(err)
	}

	h := newFakeHost()
	c, err := New(Config{DataDir: filepath.Join(dir, "cloister"), LinkFile: filepath.Join(dir, "bot-org", "org-link.json")}, h)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	set := func(state string, forge bool) {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.st.DeviceID, c.st.DeviceState = "dev_1", state
		c.st.RepoWorkspaces = map[string]*RepoWS{"ws_app": {AlcoveID: "ws_app", Repo: "org/app", Name: "app", Dir: clone}}
		c.st.Forge = nil
		if forge {
			c.st.Forge = &Forge{ForgeCredential: cloister.ForgeCredential{BaseURL: srv.URL, Login: login, Token: token}, DeviceID: "dev_1"}
		}
	}
	fetch := func(ws, worktree string) (alcove.FetchResult, string) {
		t.Helper()
		out, err := c.CodeDelivery(context.Background(), alcove.CodeDelivery{Op: "fetch", WorkspaceID: ws, Worktree: worktree})
		if err != nil {
			t.Fatalf("fetch %s %s: %v", ws, worktree, err)
		}
		res, ok := out.(alcove.FetchResult)
		if !ok {
			t.Fatalf("fetch answered %T", out)
		}
		b, _ := json.Marshal(out)
		return res, string(b)
	}
	leaks := func(what, s string) {
		t.Helper()
		if strings.Contains(s, token) || strings.Contains(s, basic) || strings.Contains(strings.ToLower(s), "extraheader") {
			t.Fatalf("%s holds the member's credential: %s", what, s)
		}
	}

	// Refused before git runs.
	set("approved", true)
	for _, x := range []struct{ name, ws, worktree string }{
		{"unknown workspace", "ws_other", clone},
		{"another folder", "ws_app", seed},
		{"a folder inside the repository", "ws_app", filepath.Join(clone, ".git")},
		{"no folder", "ws_app", ""},
	} {
		if res, raw := fetch(x.ws, x.worktree); res.OK || res.Reason == "" {
			t.Fatalf("%s: %s", x.name, raw)
		}
	}
	set("pending", true)
	if res, raw := fetch("ws_app", clone); res.OK || res.Reason == "" {
		t.Fatalf("unapproved device: %s", raw)
	}
	// So far only the member's clone reached the server.
	_, before := seen()
	if a, m := seen(); a != 0 || m == 0 {
		t.Fatalf("before any fetch the server saw %d anonymous and %d member requests", a, m)
	}

	// Without the member's token: not ok, with a reason, and no prompt.
	set("approved", false)
	start := time.Now()
	res, raw := fetch("ws_app", clone)
	if res.OK || res.Reason == "" || time.Since(start) > 20*time.Second {
		t.Fatalf("fetch without a credential: %s after %s", raw, time.Since(start))
	}
	if a, m := seen(); a == 0 || m != before {
		t.Fatalf("without a credential the server saw %d anonymous and %d member requests (had %d)", a, m, before)
	}
	anonBefore, _ := seen()

	// With it, through the symbolic link: trunk's new commit, fetched with the token only.
	set("approved", true)
	res, raw = fetch("ws_app", link)
	if !res.OK || res.Branch != "trunk" || res.SHA != trunk {
		t.Fatalf("fetch: %s, want trunk at %s", raw, trunk)
	}
	if got := run(clone, "rev-parse", "refs/remotes/origin/trunk"); got != trunk {
		t.Fatalf("origin/trunk is %s, want %s", got, trunk)
	}
	if a, m := seen(); a != anonBefore || m <= before {
		t.Fatalf("the fetch made %d anonymous and %d member requests", a-anonBefore, m-before)
	}
	leaks("the answer", raw)
	cfg, err := os.ReadFile(filepath.Join(clone, ".git", "config"))
	if err != nil {
		t.Fatal(err)
	}
	leaks(".git/config", string(cfg))
	h.mu.Lock()
	logs := strings.Join(h.logs, "\n")
	h.mu.Unlock()
	leaks("the log", logs)
	if !strings.Contains(logs, "fetched trunk of org/app") {
		t.Fatalf("log: %s", logs)
	}
}

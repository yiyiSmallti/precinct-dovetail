package core

// onCodeDelivery op fetch against a real git smart-HTTP server (git
// http-backend) that, like the organisation's Gitea for a private
// repository, answers 401 to any request without a member token it
// accepts. Alcove asks for the fetch before a coding task's worktree starts
// from origin's default branch, because its own git has no credential for
// that Gitea.
//
// Ways the op can be wrong, and what here rules each out:
//   - git runs without the member's token (or with it only for some of the
//     three commands): the server refuses anonymous requests, the answer
//     must be ok, and every request the server took must bear the token;
//   - it uses a token push would not: an OAuth token about to run out, or
//     one Gitea no longer takes, rather than renewing it as a push does
//     (TestCodeFetchRenewsOAuthToken);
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
	"fmt"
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

const forgeLogin = "zhangsan"

// orgGitea is the organisation's Gitea: org/app, default branch trunk and a
// branch feature, served over smart HTTP to Basic credentials of forgeLogin
// with an accepted token only; clone is the member's clone of it,
// single-branch on feature, and trunk has moved on since (to Trunk).
type orgGitea struct {
	URL, Clone, Trunk string
	run               func(cwd string, args ...string) string

	mu                sync.Mutex
	accepted          map[string]bool
	anonymous, member int
}

func basicOf(token string) string {
	return base64.StdEncoding.EncodeToString([]byte(forgeLogin + ":" + token))
}

func (g *orgGitea) accept(token string) { g.mu.Lock(); g.accepted[token] = true; g.mu.Unlock() }

// seen is how many requests the server refused for want of an accepted
// token, and how many it took.
func (g *orgGitea) seen() (refused, taken int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.anonymous, g.member
}

func startOrgGitea(t *testing.T, cloneToken string) *orgGitea {
	t.Helper()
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
	g := &orgGitea{accepted: map[string]bool{cloneToken: true}}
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
	bare := filepath.Join(root, "org", "app.git")
	g.run(dir, "init", "-q", "--bare", "-b", "trunk", bare)
	seed := filepath.Join(dir, "seed")
	g.run(dir, "init", "-q", "-b", "trunk", seed)
	os.WriteFile(filepath.Join(seed, "a.txt"), []byte("one\n"), 0o644)
	g.run(seed, "add", "-A")
	g.run(seed, "commit", "-q", "-m", "one")
	g.run(seed, "push", "-q", bare, "trunk", "trunk:feature")

	backend := &cgi.Handler{Path: gitBin, Args: []string{"http-backend"}, InheritEnv: []string{"PATH"},
		Env: []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		ok := false
		for tok := range g.accepted {
			ok = ok || r.Header.Get("Authorization") == "Basic "+basicOf(tok)
		}
		if !ok {
			g.anonymous++
			g.mu.Unlock()
			w.Header().Set("WWW-Authenticate", `Basic realm="Gitea"`)
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}
		g.member++
		g.mu.Unlock()
		backend.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	g.URL = srv.URL

	// The token for cloning is given for that one command only.
	g.Clone = filepath.Join(dir, "clone")
	g.run(dir, "-c", "http.extraHeader=Authorization: Basic "+basicOf(cloneToken), "clone", "-q", "--single-branch", "-b", "feature", srv.URL+"/org/app.git", g.Clone)
	os.WriteFile(filepath.Join(seed, "a.txt"), []byte("two\n"), 0o644)
	g.run(seed, "commit", "-q", "-am", "two")
	g.run(seed, "push", "-q", bare, "trunk")
	g.Trunk = g.run(bare, "rev-parse", "refs/heads/trunk")
	return g
}

// fetchOp is op fetch of workspace ws at worktree, and its answer as sent.
func fetchOp(t *testing.T, c *Core, ws, worktree string) (alcove.FetchResult, string) {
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

// noLeak fails when s holds one of tokens, its Basic form, or git's
// extraHeader setting.
func noLeak(t *testing.T, what, s string, tokens ...string) {
	t.Helper()
	for _, tok := range tokens {
		if strings.Contains(s, tok) || strings.Contains(s, basicOf(tok)) {
			t.Fatalf("%s holds the member's credential: %s", what, s)
		}
	}
	if strings.Contains(strings.ToLower(s), "extraheader") {
		t.Fatalf("%s holds git's extraHeader: %s", what, s)
	}
}

func TestCodeFetch(t *testing.T) {
	const token = "gitea-device-token-7f3a"
	g := startOrgGitea(t, token)
	dir := t.TempDir()
	link := filepath.Join(dir, "link")
	if err := os.Symlink(g.Clone, link); err != nil {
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
		c.st.RepoWorkspaces = map[string]*RepoWS{"ws_app": {AlcoveID: "ws_app", Repo: "org/app", Name: "app", Dir: g.Clone}}
		c.st.Forge = nil
		if forge {
			c.st.Forge = &Forge{ForgeCredential: cloister.ForgeCredential{BaseURL: g.URL, Login: forgeLogin, Token: token, Kind: "provisioned"}, DeviceID: "dev_1"}
		}
	}

	// Refused before git runs.
	set("approved", true)
	for _, x := range []struct{ name, ws, worktree string }{
		{"unknown workspace", "ws_other", g.Clone},
		{"another folder", "ws_app", dir},
		{"a folder inside the repository", "ws_app", filepath.Join(g.Clone, ".git")},
		{"no folder", "ws_app", ""},
	} {
		if res, raw := fetchOp(t, c, x.ws, x.worktree); res.OK || res.Reason == "" {
			t.Fatalf("%s: %s", x.name, raw)
		}
	}
	set("pending", true)
	if res, raw := fetchOp(t, c, "ws_app", g.Clone); res.OK || res.Reason == "" {
		t.Fatalf("unapproved device: %s", raw)
	}
	// So far only the member's clone reached the server.
	refused, before := g.seen()
	if refused != 0 || before == 0 {
		t.Fatalf("before any fetch the server refused %d and took %d requests", refused, before)
	}

	// Without the member's token: not ok, with a reason, and no prompt.
	set("approved", false)
	start := time.Now()
	res, raw := fetchOp(t, c, "ws_app", g.Clone)
	if res.OK || res.Reason == "" || time.Since(start) > 20*time.Second {
		t.Fatalf("fetch without a credential: %s after %s", raw, time.Since(start))
	}
	refused, taken := g.seen()
	if refused == 0 || taken != before {
		t.Fatalf("without a credential the server refused %d and took %d requests (had %d)", refused, taken, before)
	}

	// With it, through the symbolic link: trunk's new commit, fetched with the token only.
	set("approved", true)
	res, raw = fetchOp(t, c, "ws_app", link)
	if !res.OK || res.Branch != "trunk" || res.SHA != g.Trunk {
		t.Fatalf("fetch: %s, want trunk at %s", raw, g.Trunk)
	}
	if got := g.run(g.Clone, "rev-parse", "refs/remotes/origin/trunk"); got != g.Trunk {
		t.Fatalf("origin/trunk is %s, want %s", got, g.Trunk)
	}
	if r, m := g.seen(); r != refused || m <= taken {
		t.Fatalf("the fetch made %d refused and %d taken requests", r-refused, m-taken)
	}
	noLeak(t, "the answer", raw, token)
	cfg, err := os.ReadFile(filepath.Join(g.Clone, ".git", "config"))
	if err != nil {
		t.Fatal(err)
	}
	noLeak(t, ".git/config", string(cfg), token)
	h.mu.Lock()
	logs := strings.Join(h.logs, "\n")
	h.mu.Unlock()
	noLeak(t, "the log", logs, token)
	if !strings.Contains(logs, "fetched trunk of org/app") {
		t.Fatalf("log: %s", logs)
	}
}

// A member who bound their own Gitea account holds a short-lived OAuth
// token. One about to run out, which Gitea no longer takes, is replaced
// before the fetch, as before a push.
func TestCodeFetchRenewsOAuthToken(t *testing.T) {
	g := startOrgGitea(t, "clone-token")
	c, fc, h, _ := setup(t, Config{})
	var issued []string
	var hh http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/access/forge-credential" {
			fc.serve(w, r)
			return
		}
		fc.mu.Lock()
		authed := r.Header.Get("Authorization") == "Bearer "+fc.token() && fc.approved
		tok := fmt.Sprintf("oauth-%d", len(issued)+1)
		if authed {
			issued = append(issued, tok)
		}
		fc.mu.Unlock()
		if !authed {
			apiErr(w, 401, "unauthorized", false)
			return
		}
		g.accept(tok)
		writeJSON(w, 200, map[string]any{"base_url": g.URL, "login": forgeLogin, "token": tok, "kind": "oauth",
			"expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339)})
	})
	fc.handler.Store(&hh)
	joinByInvite(t, c, fc)
	eventually(t, "the Gitea credential", func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.st.DeviceState == "approved" && c.st.Forge != nil && c.st.Forge.Token != ""
	})
	// The token held runs out in a minute, and Gitea takes it no more.
	const stale = "oauth-stale"
	fc.mu.Lock()
	had := len(issued)
	fc.mu.Unlock()
	c.mu.Lock()
	c.st.Forge.Token, c.st.Forge.ExpiresAt = stale, time.Now().Add(time.Minute)
	c.st.RepoWorkspaces = map[string]*RepoWS{"ws_app": {AlcoveID: "ws_app", Repo: "org/app", Name: "app", Dir: g.Clone}}
	c.mu.Unlock()
	refused, _ := g.seen()

	res, raw := fetchOp(t, c, "ws_app", g.Clone)
	if !res.OK || res.Branch != "trunk" || res.SHA != g.Trunk {
		t.Fatalf("fetch: %s, want trunk at %s", raw, g.Trunk)
	}
	fc.mu.Lock()
	renewed := issued[had:]
	fc.mu.Unlock()
	if len(renewed) == 0 {
		t.Fatal("the fetch went without asking for a new token")
	}
	if r, _ := g.seen(); r != refused {
		t.Fatalf("the server refused %d requests of the fetch: the stale token was sent", r-refused)
	}
	c.mu.Lock()
	held := c.st.Forge.Token
	c.mu.Unlock()
	if held == stale {
		t.Fatalf("the device still holds the stale token")
	}
	cfg, _ := os.ReadFile(filepath.Join(g.Clone, ".git", "config"))
	noLeak(t, ".git/config", string(cfg), append([]string{stale}, renewed...)...)
	noLeak(t, "the answer", raw, append([]string{stale}, renewed...)...)
	h.mu.Lock()
	logs := strings.Join(h.logs, "\n")
	h.mu.Unlock()
	noLeak(t, "the log", logs, append([]string{stale}, renewed...)...)
}

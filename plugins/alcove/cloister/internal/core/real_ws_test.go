package core

// TestRealOrgWorkspace runs org workspaces against real Cloister services:
// marking a folder, sync and leases, the launch hook's gateway token
// resolved the way Gatehouse resolves it, a second device linking the same
// workspace read-only, a cloud task with an approval card and the result
// pulled back, a failed merge of waiting session layers (layers.flush)
// stopping the sync and a cloud task's dispatch, the folder of a revoked
// device deleted, and, when the member leaves, the folders of every device
// of theirs deleted while what was written stays in the cloud. Besides the variables of TestRealCloister it
// needs:
//
//	CLOISTER_E2E_SYNC            sync base URL
//	CLOISTER_E2E_GATEWAY_SECRET  CLOISTER_GATEWAY_SECRET of access
//	CLOISTER_E2E_SERVICE_TOKEN   CLOISTER_SERVICE_TOKEN (reads the workspace once the member is gone)
//	CLOISTER_E2E_TASKS           "1" when the orchestrator runs real sandboxes

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	alcove "github.com/yiyiSmallti/precinct-dovetail/sdk/alcove-plugin-go"
	"github.com/yiyiSmallti/precinct-dovetail/sdk/alcove-plugin-go/jsonrpc"
)

func realEnv(t *testing.T) (access, bot, sync, admin string) {
	access, bot, sync, admin = os.Getenv("CLOISTER_E2E_ACCESS"), os.Getenv("CLOISTER_E2E_BOT"), os.Getenv("CLOISTER_E2E_SYNC"), os.Getenv("CLOISTER_E2E_ADMIN")
	if access == "" || sync == "" {
		t.Skip("CLOISTER_E2E_ACCESS / CLOISTER_E2E_SYNC not set")
	}
	return
}

func waitFor(t *testing.T, what string, d time.Duration, cond func() bool) {
	t.Helper()
	for end := time.Now().Add(d); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		if cond() {
			return
		}
	}
	t.Fatalf("timed out waiting for %s", what)
}

// realJoin signs a new Core in through access's fake WeCom and has the
// admin approve it.
func realJoin(t *testing.T, name string, h *fakeHost) *Core {
	c, _ := realJoinWith(t, name, h, nil)
	return c
}

// realJoinWith is realJoin with the Config adjusted by mod first; it also
// returns the Config, to start the same device again.
func realJoinWith(t *testing.T, name string, h *fakeHost, mod func(*Config)) (*Core, Config) {
	access, bot, sync, admin := realEnv(t)
	dir := t.TempDir()
	cfg := Config{DataDir: filepath.Join(dir, "cloister"), LinkFile: filepath.Join(dir, "bot-org", "org-link.json"), Version: "e2e",
		Server: access, BotURL: bot, SyncURL: sync, PendingPoll: 200 * time.Millisecond, LinkPoll: 100 * time.Millisecond, LeaseRenew: time.Second}
	if mod != nil {
		mod(&cfg)
	}
	startFakeDaily(t, cfg.LinkFile, h)
	c, err := New(cfg, h)
	if err != nil {
		t.Fatal(err)
	}
	c.Start()
	t.Cleanup(c.Close)
	vals, _ := json.Marshal(map[string]any{"values": map[string]any{"server_url": access, "device_name": name}})
	if err := c.UIAction(context.Background(), SettingsID, "join", vals); err != nil {
		t.Fatal(err)
	}
	res, err := http.Get(c.JoinURL())
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	c.mu.Lock()
	dev := c.st.DeviceID
	c.mu.Unlock()
	adminPost(t, access+"/v1/admin/devices/"+dev+"/approve", admin, nil)
	waitFor(t, name+" connected", 30*time.Second, func() bool { return strings.Contains(c.Status(), "已连接") })
	return c, cfg
}

func adminPost(t *testing.T, url, token string, body any) map[string]any {
	t.Helper()
	var rd *bytes.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	} else {
		rd = bytes.NewReader(nil)
	}
	req, _ := http.NewRequest("POST", url, rd)
	req.Header.Set("Authorization", "Bearer "+token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var out map[string]any
	json.NewDecoder(res.Body).Decode(&out)
	if res.StatusCode >= 300 {
		t.Fatalf("POST %s: %d %v", url, res.StatusCode, out)
	}
	return out
}

func ws(c *Core, id string) OrgWS {
	c.mu.Lock()
	defer c.mu.Unlock()
	if w := c.st.Workspaces[id]; w != nil {
		return *w
	}
	return OrgWS{}
}

func TestRealOrgWorkspace(t *testing.T) {
	access, _, _, admin := realEnv(t)
	ctx := context.Background()
	root := t.TempDir()
	dirA, dirB, personal := filepath.Join(root, "A", "季度报告"), filepath.Join(root, "B", "季度报告"), filepath.Join(root, "A", "个人笔记")
	for _, d := range []string{dirA, dirB, personal} {
		os.MkdirAll(d, 0o755)
	}
	os.WriteFile(filepath.Join(dirA, "notes.md"), []byte("# 季度报告\n"), 0o644)
	os.MkdirAll(filepath.Join(dirA, "data"), 0o755)
	os.WriteFile(filepath.Join(dirA, "data", "q3.csv"), []byte("month,amount\n7,100\n"), 0o644)

	hA := newFakeHost()
	hA.ws = []alcove.Workspace{{ID: "wA", Name: "季度报告", Dir: dirA, Profile: "default"}, {ID: "wP", Name: "个人笔记", Dir: personal, Profile: "default"}}
	A := realJoin(t, "张三的笔记本", hA)
	A.loadWorkspaces(ctx)

	// ---------- mark: register, take the lease, push revision 1 ----------
	// Each folder's choice is applied by its own danger button.
	submit := func(c *Core, values map[string]any) error {
		b, _ := json.Marshal(map[string]any{"values": values})
		for k, v := range values {
			if id, ok := strings.CutPrefix(k, "mark:"); ok && v != "" {
				if err := c.UIAction(ctx, SettingsID, "mark_apply:"+id, b); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if err := submit(A, map[string]any{"mark:wA": "new:internal", "mark:wP": ""}); err != nil {
		t.Fatal(err)
	}
	a := ws(A, "wA")
	if a.CloudID == "" || !a.holding() || a.Revision != 1 || len(a.Files) != 2 || a.DataClass != "internal" {
		t.Fatalf("after marking: %+v", a)
	}
	if ws(A, "wP").CloudID != "" {
		t.Fatal("the personal workspace was marked")
	}
	t.Logf("marked: %s revision %d", a.CloudID, a.Revision)

	// ---------- launch hook: personal vs org, the gateway token resolves ----------
	if env, prov := A.LaunchHook(ctx, "wP"); env[EnvOwner] != "personal" || env[EnvGatewayTok] != "" || prov != nil {
		t.Fatalf("personal launch env: %v %v", env, prov)
	}
	if hA.owner("wA") != PluginName || hA.owner("wP") != "" {
		t.Fatalf("attach: wA owner %q, wP owner %q", hA.owner("wA"), hA.owner("wP"))
	}
	env, prov := A.LaunchHook(ctx, "wA")
	if prov == nil || prov.Route != GatewayRoute || prov.Model != GatewayModel || env[EnvGatewayURL] == "" {
		t.Fatalf("org launch provider: %v %v", prov, env)
	}
	if cred, err := os.ReadFile(env[EnvCredFile]); err != nil || !strings.Contains(string(cred), env[EnvGatewayTok]) {
		t.Fatalf("credential file %q: %v %q", env[EnvCredFile], err, cred)
	}
	credA := env[EnvCredFile]
	if env[EnvOwner] == "" || !strings.HasPrefix(env[EnvOwner], "org:") || env[EnvGatewayTok] == "" || env[EnvWorkspace] != a.CloudID || env[EnvReadOnly] != "" || env[EnvBlocked] != "" {
		t.Fatalf("org launch env: %v", env)
	}
	if secret := os.Getenv("CLOISTER_E2E_GATEWAY_SECRET"); secret != "" {
		ctxR := adminPost(t, access+"/v1/gateway/resolve", secret, map[string]string{"token": env[EnvGatewayTok]})
		if ctxR["workspace_id"] != a.CloudID || ctxR["data_class"] != "internal" {
			t.Fatalf("resolve: %v", ctxR)
		}
		t.Logf("gateway context: user %v, instance %v, groups %v", ctxR["user"], ctxR["instance_id"], ctxR["allowed_groups"])
	}

	// ---------- edit and sync: revision 2 ----------
	os.WriteFile(filepath.Join(dirA, "notes.md"), []byte("# 季度报告\n\n初稿\n"), 0o644)
	os.WriteFile(filepath.Join(dirA, "summary.md"), []byte("摘要\n"), 0o644)
	if err := A.UIAction(ctx, SettingsID, "sync:wA", []byte(`{"values":{}}`)); err != nil {
		t.Fatal(err)
	}
	if a = ws(A, "wA"); a.Revision != 2 || len(a.Files) != 3 {
		t.Fatalf("after sync: %+v", a)
	}
	if err := A.syncNow(ctx, "wA"); err != nil || ws(A, "wA").Revision != 2 {
		t.Fatalf("an unchanged sync made a revision: %v %d", err, ws(A, "wA").Revision)
	}

	// ---------- a second device links the workspace: pulled, read-only ----------
	hB := newFakeHost()
	hB.ws = []alcove.Workspace{{ID: "wB", Name: "季度报告", Dir: dirB, Profile: "default"}}
	B := realJoin(t, "张三的台式机", hB)
	B.loadWorkspaces(ctx)
	waitFor(t, "the cloud list on B", 10*time.Second, func() bool { B.mu.Lock(); defer B.mu.Unlock(); return len(B.cloudWS) == 1 })
	if err := submit(B, map[string]any{"mark:wB": "link:" + a.CloudID}); err != nil {
		t.Fatal(err)
	}
	b := ws(B, "wB")
	got, _ := os.ReadFile(filepath.Join(dirB, "notes.md"))
	if b.Revision != 2 || b.holding() || b.Holder.Kind != "device" || string(got) != "# 季度报告\n\n初稿\n" {
		t.Fatalf("B after linking: %+v, notes %q", b, got)
	}
	if env, prov := B.LaunchHook(ctx, "wB"); env[EnvReadOnly] != "1" || env[EnvGatewayTok] == "" || prov == nil || hB.owner("wB") != PluginName {
		t.Fatalf("B launch env: %v", env)
	}
	if _, err := B.push(ctx, "wB"); err != errReadOnly {
		t.Fatalf("B push while A holds the lease: %v", err)
	}
	t.Log("second device linked read-only at revision 2")

	// A turns summary.md into a folder; B edited notes.md meanwhile. B's
	// pull makes room for the folder and keeps its own notes.md aside.
	os.Remove(filepath.Join(dirA, "summary.md"))
	os.MkdirAll(filepath.Join(dirA, "summary.md"), 0o755)
	os.WriteFile(filepath.Join(dirA, "summary.md", "part1.md"), []byte("第一部分\n"), 0o644)
	os.WriteFile(filepath.Join(dirA, "notes.md"), []byte("# 季度报告\n\n二稿\n"), 0o644)
	if err := A.syncNow(ctx, "wA"); err != nil || ws(A, "wA").Revision != 3 {
		t.Fatalf("A revision 3: %v %+v", err, ws(A, "wA"))
	}
	os.WriteFile(filepath.Join(dirB, "notes.md"), []byte("B 的修改\n"), 0o644)
	if err := B.syncNow(ctx, "wB"); err != nil {
		t.Fatal(err)
	}
	part, _ := os.ReadFile(filepath.Join(dirB, "summary.md", "part1.md"))
	notesB, _ := os.ReadFile(filepath.Join(dirB, "notes.md"))
	kept, _ := filepath.Glob(filepath.Join(dirB, "notes.本机修改-*.md"))
	if string(part) != "第一部分\n" || string(notesB) != "# 季度报告\n\n二稿\n" || len(kept) != 1 {
		t.Fatalf("B after the transition: part %q notes %q kept %v", part, notesB, kept)
	}
	if b, _ := os.ReadFile(kept[0]); string(b) != "B 的修改\n" {
		t.Fatalf("B's own edit: %q", b)
	}
	t.Log("file-to-folder transition and B's local edit kept aside")

	// ---------- session layers: a failed merge stops the sync and the dispatch ----------
	// Alcove's layers.flush fails (the waiting edits are not in the
	// folder): neither the sync button nor a cloud task may commit the
	// folder as if they were. An Alcove without layers.flush has nothing
	// to merge and syncs as before.
	setFlush := func(f func(string) (int, error)) { hA.mu.Lock(); hA.flush = f; hA.mu.Unlock() }
	flushes := 0
	setFlush(func(string) (int, error) { flushes++; return 0, errors.New("layerfs: merge conflict in notes.md") })
	os.WriteFile(filepath.Join(dirA, "draft.md"), []byte("草稿\n"), 0o644)
	if err := A.syncNow(ctx, "wA"); err == nil || !strings.Contains(err.Error(), "merge conflict") || ws(A, "wA").Revision != 3 {
		t.Fatalf("sync with a failed layers.flush: %v, revision %d", err, ws(A, "wA").Revision)
	}
	held, err := A.dispatchTask(ctx, "wA", "整理草稿", "standard", "", "整理草稿", nil)
	if a = ws(A, "wA"); err == nil || held != "" || a.Revision != 3 || !a.holding() {
		t.Fatalf("dispatch with a failed layers.flush: task %q %v, %+v", held, err, a)
	}
	if flushes != 2 {
		t.Fatalf("layers.flush ran %d times, want 2 (sync, then the dispatch's push retrying it)", flushes)
	}
	setFlush(func(string) (int, error) {
		return 0, &jsonrpc.Error{Code: jsonrpc.CodeMethodNotFound, Message: "unknown method layers.flush"}
	})
	if err := A.syncNow(ctx, "wA"); err != nil || ws(A, "wA").Revision != 4 {
		t.Fatalf("sync on a host without layers.flush: %v, revision %d", err, ws(A, "wA").Revision)
	}
	setFlush(func(string) (int, error) {
		return 1, os.WriteFile(filepath.Join(dirA, "merged.md"), []byte("会话层合并的修改\n"), 0o644)
	})
	if err := A.syncNow(ctx, "wA"); err != nil || ws(A, "wA").Revision != 5 || ws(A, "wA").Files["merged.md"].SHA256 == "" {
		t.Fatalf("sync after a successful merge: %v, %+v", err, ws(A, "wA"))
	}
	setFlush(nil)
	if err := B.syncNow(ctx, "wB"); err != nil || ws(B, "wB").Revision != 5 {
		t.Fatalf("B after the merges: %v, revision %d", err, ws(B, "wB").Revision)
	}
	t.Log("a failed layers.flush stopped the sync and the dispatch; unsupported is a no-op; a merge is synced")

	if os.Getenv("CLOISTER_E2E_TASKS") == "1" {
		// ---------- cloud task: approval card, result pulled back ----------
		vals, _ := json.Marshal(map[string]any{"values": map[string]any{"task:wA": "把季度报告写完，发送前请 approve", "tier:wA": "standard"}})
		if err := A.UIAction(ctx, SettingsID, "dispatch:wA", vals); err != nil {
			t.Fatal(err)
		}
		a = ws(A, "wA")
		if a.holding() || a.Holder.Kind != "task" {
			t.Fatalf("after dispatch: %+v", a)
		}
		if env, _ := A.LaunchHook(ctx, "wA"); env[EnvReadOnly] != "1" {
			t.Fatalf("launch env while the task runs: %v", env)
		}
		task := a.Holder.ID
		card := func() alcove.InboxItem { it, _ := hA.item(taskCardPrefix + task); return it }
		waitFor(t, "the approval on the task card", 90*time.Second, func() bool {
			it := card()
			return it.Card != nil && len(it.Card.Actions) > 0 && strings.HasPrefix(it.Card.Actions[0].ID, "approve:")
		})
		t.Logf("task card: %s", card().Card.Body)
		if err := A.UIAction(ctx, taskCardPrefix+task, card().Card.Actions[0].ID, nil); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "the result pulled back", 90*time.Second, func() bool {
			a := ws(A, "wA")
			return a.holding() && a.Revision > 5
		})
		notes, _ := os.ReadFile(filepath.Join(dirA, "notes.md"))
		A.mu.Lock()
		st := A.st.Tasks[task].State
		A.mu.Unlock()
		if !strings.Contains(string(notes), "- run at") || st != "finished" {
			t.Fatalf("after the task: state %s, notes %q", st, notes)
		}
		t.Logf("task %s finished; revision %d pulled: %q", task, ws(A, "wA").Revision, notes)
		// B follows with a sync.
		if err := B.syncNow(ctx, "wB"); err != nil || ws(B, "wB").Revision != ws(A, "wA").Revision {
			t.Fatalf("B sync: %v %+v", err, ws(B, "wB"))
		}
	}

	// ---------- revoke: that device's folder goes, the others stay ----------
	dirC := filepath.Join(root, "C", "季度报告")
	os.MkdirAll(dirC, 0o755)
	hC := newFakeHost()
	hC.ws = []alcove.Workspace{{ID: "wC", Name: "季度报告", Dir: dirC, Profile: "default"}}
	C := realJoin(t, "张三的旧电脑", hC)
	C.loadWorkspaces(ctx)
	waitFor(t, "the cloud list on C", 10*time.Second, func() bool { C.mu.Lock(); defer C.mu.Unlock(); return len(C.cloudWS) == 1 })
	if err := submit(C, map[string]any{"mark:wC": "link:" + ws(A, "wA").CloudID}); err != nil {
		t.Fatal(err)
	}
	C.mu.Lock()
	devC := C.st.DeviceID
	C.mu.Unlock()
	adminPost(t, access+"/v1/admin/devices/"+devC+"/revoke", admin, nil)
	waitFor(t, "C wiped", 15*time.Second, func() bool { _, err := os.Stat(dirC); return os.IsNotExist(err) })
	waitFor(t, "wC detached from the plugin", 10*time.Second, func() bool { return hC.owner("wC") == "" })
	if !A.joined() || !B.joined() {
		t.Fatalf("revoking one device took others along: A %v, B %v", A.joined(), B.joined())
	}
	for _, d := range []string{dirA, dirB} {
		if _, err := os.Stat(d); err != nil {
			t.Fatalf("revoking C removed %s: %v", d, err)
		}
	}
	// A device revoked on its own is owed no export: Cloister says so, and
	// it stays that way however often the device asks.
	if p := pending(C); len(p) != 1 {
		t.Fatalf("C after the revoke: %+v", p)
	}

	// ---------- leave: the member leaves, every device of theirs is wiped ----------
	cloudID := ws(A, "wA").CloudID
	os.WriteFile(filepath.Join(dirA, "late.md"), []byte("退出前写的\n"), 0o644)
	if err := A.UIAction(ctx, SettingsID, "leave", nil); err != nil {
		t.Fatal(err)
	}
	// Not at once when a sync is under way at that moment (the leases are renewed every second here): the folder goes
	// as soon as that sync has stopped.
	waitFor(t, "A's org folder gone", 10*time.Second, func() bool { _, err := os.Stat(dirA); return os.IsNotExist(err) })
	if _, err := os.Stat(filepath.Join(personal)); err != nil {
		t.Fatalf("the personal folder went too: %v", err)
	}
	waitFor(t, "wA detached from the plugin", 10*time.Second, func() bool { return hA.owner("wA") == "" })
	if _, err := os.Stat(credA); !os.IsNotExist(err) {
		t.Fatalf("A's gateway credential file is still there: %v", err)
	}
	// The departure is the member's, not the device's: B, which did not
	// ask to leave, is wiped as well.
	waitFor(t, "B wiped by the departure", 15*time.Second, func() bool { _, err := os.Stat(dirB); return os.IsNotExist(err) && !B.joined() })
	waitFor(t, "wB detached from the plugin", 10*time.Second, func() bool { return hB.owner("wB") == "" })
	// What A wrote before leaving was handed in first, and the org
	// workspace stays in the cloud. The member's own tokens died with the
	// departure, so this reads it as a Cloister service on their behalf.
	req, _ := http.NewRequest("GET", os.Getenv("CLOISTER_E2E_SYNC")+"/v1/sync/workspaces/"+cloudID+"/revisions/latest", nil)
	req.Header.Set("Authorization", "Bearer "+os.Getenv("CLOISTER_E2E_SERVICE_TOKEN"))
	req.Header.Set("X-Cloister-On-Behalf-Of", os.Getenv("CLOISTER_E2E_USER"))
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != 200 || !strings.Contains(string(body), `"late.md"`) {
		t.Fatalf("the workspace in the cloud after the departure: %d %.400s", res.StatusCode, body)
	}
	// Say what ran: the cloud task needs real sandboxes and is skipped without them.
	task := "cloud task skipped (no real sandboxes)"
	if os.Getenv("CLOISTER_E2E_TASKS") == "1" {
		task = "cloud task"
	}
	fmt.Fprintf(os.Stderr, "real Cloister org workspaces: mark, sync, gateway token, second device, failed layers.flush stopping sync and dispatch, %s, revoke of one device, departure wiping every device all passed\n", task)
}

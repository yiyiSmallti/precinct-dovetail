package core

// What must not lose the person's data or leave them stuck: a refused
// refresh token that does not say "revoked", handing the write lease back,
// and the settings page saying what leaving and the offline grace delete.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	alcove "github.com/yiyiSmallti/precinct-dovetail/sdk/alcove-plugin-go"

	"github.com/yiyiSmallti/precinct-dovetail/plugins/alcove/cloister/internal/cloister"
)

func noticeSays(c *Core, s string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, n := range c.st.Notices {
		if strings.Contains(n.Item.Text, s) {
			return true
		}
	}
	return false
}

func pageText(c *Core) string {
	b, _ := json.Marshal(c.Page())
	var s string
	// Unescape the JSON so the Chinese reads as written.
	var v any
	json.Unmarshal(b, &v)
	var walk func(any)
	walk = func(x any) {
		switch x := x.(type) {
		case string:
			s += x + "\n"
		case []any:
			for _, e := range x {
				walk(e)
			}
		case map[string]any:
			for _, e := range x {
				walk(e)
			}
		}
	}
	walk(v)
	return s
}

// A 401 that does not say the device was revoked only signs the device
// out: the folder and its unsynced edit stay, and joining the same
// organization again picks the workspace up.
func TestRefreshRefusedKeepsFolders(t *testing.T) {
	c, _ := newInvCore(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		apiErr(w, 401, "unauthorized", false)
	}))
	dir := c.st.Workspaces[invWS].Dir
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "draft.txt"), []byte("not synced"), 0o644); err != nil {
		t.Fatal(err)
	}
	c.mu.Lock()
	c.token = "" // needs a refresh
	c.st.Workspaces[invWS].LeaseToken = "lt-1"
	c.mu.Unlock()
	if _, err := c.authToken(context.Background()); !errors.Is(err, errNotJoined) {
		t.Fatalf("authToken after a refused refresh: %v", err)
	}
	time.Sleep(50 * time.Millisecond)
	if _, err := os.Stat(filepath.Join(dir, "draft.txt")); err != nil {
		t.Fatalf("the unsynced edit is gone: %v", err)
	}
	c.mu.Lock()
	st := c.st.DeviceState
	w := c.st.Workspaces[invWS]
	c.mu.Unlock()
	if st != stateSignedOut || w == nil || w.LeaseToken != "" {
		t.Fatalf("state %q, workspace %+v", st, w)
	}
	if !noticeSays(c, "组织文件夹先保留在本机") || !strings.Contains(c.Status(), "请重新扫码加入") {
		t.Fatalf("not told: status %q", c.Status())
	}
	if env, p := c.LaunchHook(context.Background(), invWS); p != nil || env[EnvGatewayTok] != "" {
		t.Fatalf("a signed-out device still runs the org workspace: %v", env)
	}
	if !strings.Contains(pageText(c), "重新加入") {
		t.Fatal("the page does not offer joining again")
	}
	// Joining the same organization as the same member again.
	c.mu.Lock()
	err := c.adoptGrantLocked(cloister.Grant{OrgID: "org_t", OrgUserID: "u1", DeviceID: "dev_new", DeviceState: "approved", RefreshToken: "rt-new", OrgToken: "t", ExpiresAt: time.Now().Add(time.Hour)})
	c.mu.Unlock()
	if err := c.afterJoin(err); err != nil {
		t.Fatal(err)
	}
	c.mu.Lock()
	w = c.st.Workspaces[invWS]
	c.mu.Unlock()
	if w == nil || w.CloudID != invCloud {
		t.Fatal("the folder was not picked up again")
	}
	if _, err := os.Stat(filepath.Join(dir, "draft.txt")); err != nil {
		t.Fatalf("the unsynced edit is gone after joining again: %v", err)
	}
}

// Joining another organization (or as someone else) does not hand the
// folders of the old membership over: they are deleted.
func TestRejoinOtherOrgDropsFolders(t *testing.T) {
	c, _ := newInvCore(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		apiErr(w, 401, "unauthorized", false)
	}))
	dir := c.st.Workspaces[invWS].Dir
	os.MkdirAll(dir, 0o755)
	c.mu.Lock()
	c.token = ""
	c.mu.Unlock()
	c.authToken(context.Background())
	c.mu.Lock()
	err := c.adoptGrantLocked(cloister.Grant{OrgID: "org_other", OrgUserID: "u9", DeviceID: "d9", DeviceState: "pending", RefreshToken: "rt"})
	c.mu.Unlock()
	if err := c.afterJoin(err); err != nil {
		t.Fatal(err)
	}
	eventually(t, "old folder deleted", func() bool { _, err := os.Stat(dir); return os.IsNotExist(err) })
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.st.Workspaces) != 0 || c.st.OrgID != "org_other" {
		t.Fatalf("state: %+v", c.st)
	}
}

// "revoked" still wipes; a rejected pending device is told so when the
// server says it.
func TestRevokedWipesRejectedSaysSo(t *testing.T) {
	for _, tc := range []struct{ state, want string }{{"", "本设备已被组织撤销"}, {"rejected", "组织管理员没有批准这台设备"}} {
		c, _ := newInvCore(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body := map[string]any{"error": "revoked", "message": "device x", "wipe": true}
			if tc.state != "" {
				body["device_state"] = tc.state
			}
			writeJSON(w, 401, body)
		}))
		c.mu.Lock()
		c.token = ""
		c.mu.Unlock()
		if _, err := c.authToken(context.Background()); !errors.Is(err, errWiped) {
			t.Fatalf("%q: %v", tc.state, err)
		}
		if !noticeSays(c, tc.want) {
			t.Fatalf("%q: notice does not say %q", tc.state, tc.want)
		}
	}
}

// 交出写入权: the folder is pushed first, then the lease goes back, and
// the renewal loop does not take it again until 取回写入权.
func TestYieldLease(t *testing.T) {
	var mu sync.Mutex
	var calls []string
	c, _ := newInvCore(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls = append(calls, r.URL.Path)
		mu.Unlock()
		switch {
		case strings.HasSuffix(r.URL.Path, "/revisions"):
			writeJSON(w, 200, map[string]any{"workspace_id": invCloud, "revision": 1})
		case strings.HasSuffix(r.URL.Path, "/release"):
			w.WriteHeader(204)
		case strings.HasSuffix(r.URL.Path, "/acquire"):
			writeJSON(w, 200, map[string]any{"resource": "workspace:" + invCloud, "lease_token": "lt-2", "generation": 3,
				"holder": map[string]string{"kind": "device", "id": invDev}, "state": "held"})
		case strings.Contains(r.URL.Path, "/revisions/"):
			apiErr(w, 404, "not_found", false)
		default:
			apiErr(w, 404, "not_found", false)
		}
	}))
	os.MkdirAll(c.st.Workspaces[invWS].Dir, 0o755)
	c.mu.Lock()
	c.st.Workspaces[invWS].LeaseToken = "lt-1"
	c.mu.Unlock()
	if !strings.Contains(pageText(c), "交出写入权") || !strings.Contains(pageText(c), "本机持有写入权") {
		t.Fatal("the holding row offers no hand-back")
	}
	if err := c.UIAction(context.Background(), SettingsID, "release:"+invWS, nil); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	got := strings.Join(calls, " ")
	mu.Unlock()
	if i, j := strings.Index(got, "/revisions"), strings.Index(got, "/release"); i < 0 || j < i {
		t.Fatalf("not pushed before release: %s", got)
	}
	c.mu.Lock()
	w := *c.st.Workspaces[invWS]
	c.mu.Unlock()
	if w.holding() || !w.Yielded {
		t.Fatalf("after yielding: %+v", w)
	}
	if !strings.Contains(pageText(c), "本机已交出写入权") {
		t.Fatal("the row does not say the lease was handed back")
	}
	mu.Lock()
	calls = nil
	mu.Unlock()
	c.renewAll(context.Background())
	mu.Lock()
	got = strings.Join(calls, " ")
	mu.Unlock()
	if strings.Contains(got, "/acquire") {
		t.Fatalf("renewal took the lease again: %s", got)
	}
	if err := c.UIAction(context.Background(), SettingsID, "take:"+invWS, nil); err != nil {
		t.Fatal(err)
	}
	if c.invToken() != "lt-2" {
		t.Fatal("取回写入权 did not take the lease")
	}
}

// A workspace removed from Alcove is pushed and handed back, and not
// renewed.
func TestRemovedWorkspaceHandsBack(t *testing.T) {
	var mu sync.Mutex
	var calls []string
	c, _ := newInvCore(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls = append(calls, r.URL.Path)
		mu.Unlock()
		switch {
		case strings.HasSuffix(r.URL.Path, "/revisions"):
			writeJSON(w, 200, map[string]any{"workspace_id": invCloud, "revision": 1})
		case strings.HasSuffix(r.URL.Path, "/release"):
			w.WriteHeader(204)
		default:
			apiErr(w, 404, "not_found", false)
		}
	}))
	os.MkdirAll(c.st.Workspaces[invWS].Dir, 0o755)
	c.mu.Lock()
	c.st.Workspaces[invWS].LeaseToken = "lt-1"
	c.st.Workspaces[invWS].Removed = true
	c.mu.Unlock()
	c.renewAll(context.Background())
	mu.Lock()
	got := strings.Join(calls, " ")
	mu.Unlock()
	if strings.Contains(got, "/renew") || !strings.Contains(got, "/release") {
		t.Fatalf("calls: %s", got)
	}
	if c.invToken() != "" {
		t.Fatal("still holding the removed workspace")
	}
}

// The settings page names who holds the lease.
func TestHolderNamed(t *testing.T) {
	c, _ := newInvCore(t, http.NotFoundHandler())
	cases := []struct {
		h    cloister.Holder
		want string
	}{
		{cloister.Holder{Kind: "cloud_bot", ID: "b"}, "云端日常助手持有写入权"},
		{cloister.Holder{Kind: "task", ID: "t"}, "云端任务持有写入权"},
		{cloister.Holder{Kind: "device", ID: "dev_b"}, "你的另一台设备「办公室台式机」持有写入权"},
		{cloister.Holder{Kind: "device", ID: "dev_c"}, "你的另一台设备持有写入权"},
	}
	for _, tc := range cases {
		c.mu.Lock()
		c.instances = []cloister.Instance{{Kind: "device", DeviceID: "dev_b", DisplayName: "办公室台式机"}}
		c.st.Workspaces[invWS].Holder = tc.h
		c.mu.Unlock()
		if !strings.Contains(pageText(c), tc.want) {
			t.Errorf("%+v: page does not say %q", tc.h, tc.want)
		}
	}
	c.mu.Lock()
	c.st.Workspaces[invWS].Holder = cloister.Holder{Kind: "cloud_bot"}
	c.mu.Unlock()
	if env, _ := c.LaunchHook(context.Background(), invWS); env[EnvLeaseHolder] != "云端日常助手" {
		t.Fatalf("lease holder for Alcove: %q", env[EnvLeaseHolder])
	}
}

// Leaving says every device leaves and names the folders deleted here; the
// offline grace is announced, louder in its last day.
func TestLeaveAndGraceWording(t *testing.T) {
	c, _ := newInvCore(t, http.NotFoundHandler())
	page := pageText(c)
	if !strings.Contains(page, "你所有设备都会退出组织") || !strings.Contains(page, "「项目」") {
		t.Fatalf("leave help: %s", page)
	}
	c.mu.Lock()
	c.st.WorkspaceKey = &cloister.WorkspaceKey{NotAfter: time.Now().Add(72 * time.Hour).UTC().Format(time.RFC3339)}
	c.mu.Unlock()
	if s := c.Status(); !strings.Contains(s, "将删除本机的组织文件夹，请在此之前联网") || strings.Contains(s, "【注意】") {
		t.Fatalf("status: %s", s)
	}
	c.mu.Lock()
	c.st.WorkspaceKey = &cloister.WorkspaceKey{NotAfter: time.Now().Add(3 * time.Hour).UTC().Format(time.RFC3339)}
	c.mu.Unlock()
	if s := c.Status(); !strings.Contains(s, "【注意】") || !strings.Contains(s, "不到 1 天") {
		t.Fatalf("status: %s", s)
	}
	c.mu.Lock()
	c.st.DeviceState = "pending"
	c.mu.Unlock()
	if s := pageText(c); !strings.Contains(s, "组织管理员那边仍会看到这条申请") || strings.Contains(s, "撤回申请") {
		t.Fatalf("pending leave help: %s", s)
	}
}

// 设为组织工作区 is not applied by the page's generic save: only its own
// danger button does it.
func TestMarkNeedsItsOwnButton(t *testing.T) {
	c, h := newInvCore(t, http.NotFoundHandler())
	dir := filepath.Join(t.TempDir(), "a", "folder")
	os.MkdirAll(dir, 0o755)
	c.mu.Lock()
	c.known = map[string]alcove.Workspace{"wX": {ID: "wX", Name: "资料", Dir: dir}}
	c.mu.Unlock()
	vals, _ := json.Marshal(map[string]any{"values": map[string]any{"mark:wX": "new:internal"}})
	c.UIAction(context.Background(), SettingsID, "submit", vals)
	if h.owner("wX") == PluginName {
		t.Fatal("the generic save marked the folder")
	}
	if !strings.Contains(pageText(c), "会删除这个文件夹本身") {
		t.Fatal("the danger button does not say the folder is deleted")
	}
}

func TestOrgErrText(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want string
	}{
		{&cloister.Error{Status: 503, Code: "unavailable"}, "组织服务暂时不可用"},
		{&cloister.Error{Status: 403, Code: "forbidden"}, "组织暂不允许在本机运行"},
		{&os.SyscallError{Syscall: "connect", Err: errors.New("refused")}, "和组织服务通信时出错"},
	} {
		if got := orgErrText(tc.err); !strings.Contains(got, tc.want) || strings.Contains(got, "cloister") {
			t.Errorf("%v: %q", tc.err, got)
		}
	}
	_, err := http.Get("http://127.0.0.1:1/")
	if got := orgErrText(err); !strings.Contains(got, "连不上组织服务") {
		t.Errorf("unreachable: %q", got)
	}
}

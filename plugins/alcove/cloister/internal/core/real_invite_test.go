package core

// TestRealInvite joins a real Cloister with an invite code instead of the
// WeCom sign-in (Cloister API 1.8.0, for organizations whose members only
// talk to a smart bot and have no self-built app to sign in through). Same
// environment as TestRealCloister; e2e/d4-org-plugin.sh runs it.
//
// Ways it could look right while being wrong, and what rules each out:
//   - the settings page offers no way to type the code, or keeps offering it
//     after joining → the page is checked before and after;
//   - a code refused by Cloister reaching the member as a bare HTTP error →
//     a made-up code must give the plugin's own words;
//   - the code typed the way people type it (lower case, spaces) refused →
//     it is sent that way;
//   - an invite join that skips approval or never connects → the device is
//     pending until the admin approves it, then gets its policy;
//   - the code left on disk → the state file must not hold it.

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRealInvite(t *testing.T) {
	access, bot, admin, user := os.Getenv("CLOISTER_E2E_ACCESS"), os.Getenv("CLOISTER_E2E_BOT"), os.Getenv("CLOISTER_E2E_ADMIN"), os.Getenv("CLOISTER_E2E_USER")
	if access == "" {
		t.Skip("CLOISTER_E2E_ACCESS not set")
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
	adminCall := func(method, path string, body any, out any) int {
		t.Helper()
		b, _ := json.Marshal(body)
		req, _ := http.NewRequest(method, access+path, bytes.NewReader(b))
		req.Header.Set("Authorization", "Bearer "+admin)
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

	h := newFakeHost()
	dir := t.TempDir()
	cfg := Config{DataDir: filepath.Join(dir, "cloister"), LinkFile: filepath.Join(dir, "bot-org", "org-link.json"), Version: "e2e",
		Server: access, BotURL: bot, PendingPoll: 200 * time.Millisecond, LinkPoll: 100 * time.Millisecond}
	startFakeDaily(t, cfg.LinkFile, h)
	c, err := New(cfg, h)
	if err != nil {
		t.Fatal(err)
	}
	c.Start()
	t.Cleanup(c.Close)
	ctx := context.Background()
	page := func() string { b, _ := json.Marshal(c.Page()); return string(b) }

	var inv struct {
		InviteID string `json:"invite_id"`
		Code     string `json:"code"`
	}
	if st := adminCall("POST", "/v1/admin/invites", map[string]any{"org_user_id": user, "display_name": "邀请成员"}, &inv); st != 201 || inv.Code == "" {
		t.Fatalf("make an invite: %d %+v (Cloister before API 1.8.0?)", st, inv)
	}
	if p := page(); !strings.Contains(p, `"invite_code"`) || !strings.Contains(p, `"join_invite"`) {
		t.Fatalf("no invite field on the page before joining: %s", p)
	}

	act := func(code string) error {
		vals, _ := json.Marshal(map[string]any{"values": map[string]any{"server_url": access, "device_name": "邀请机", "invite_code": code}})
		return c.UIAction(ctx, SettingsID, "join_invite", vals)
	}
	if err := act("ZZZZ-ZZZZ-ZZZZ-ZZZZ-ZZZZ"); err == nil || !strings.Contains(err.Error(), "邀请码不对") {
		t.Fatalf("a made-up code: %v", err)
	}
	if c.joined() {
		t.Fatal("joined with a made-up code")
	}

	typed := " " + strings.ToLower(strings.ReplaceAll(inv.Code, "-", " ")) + " "
	if err := act(typed); err != nil {
		t.Fatalf("join with %q: %v", typed, err)
	}
	if !strings.Contains(c.Status(), "等待组织管理员批准") {
		t.Fatalf("after the invite join: %s", c.Status())
	}
	if p := page(); strings.Contains(p, `"join_invite"`) {
		t.Fatalf("the page still offers the invite after joining: %s", p)
	}
	if err := act(inv.Code); err == nil {
		t.Fatal("joined twice")
	}

	c.mu.Lock()
	dev := c.st.DeviceID
	c.mu.Unlock()
	if st := adminCall("POST", "/v1/admin/devices/"+dev+"/approve", nil, nil); st != 200 {
		t.Fatalf("approve: %d", st)
	}
	slow("policy applied", func() bool { return strings.Contains(h.policy(), `"_snapshot"`) })
	slow("connected", func() bool { return strings.Contains(c.Status(), "已连接") })

	var listed []struct {
		InviteID     string `json:"invite_id"`
		State        string `json:"state"`
		UsedByDevice string `json:"used_by_device"`
	}
	adminCall("GET", "/v1/admin/invites?state=all", nil, &listed)
	used := false
	for _, i := range listed {
		used = used || (i.InviteID == inv.InviteID && i.State == "used" && i.UsedByDevice == dev)
	}
	if !used {
		t.Fatalf("the invite is not marked used by %s: %+v", dev, listed)
	}
	norm := strings.ReplaceAll(inv.Code, "-", "")
	if s := stateFile(t, c); strings.Contains(s, inv.Code) || strings.Contains(s, norm) || strings.Contains(strings.ToUpper(s), norm) {
		t.Fatal("the invite code is in the state file")
	}
	if err := c.UIAction(ctx, SettingsID, "leave", nil); err != nil {
		t.Fatal(err)
	}
	t.Logf("real Cloister: invite join (made-up code refused, typed code accepted), approve, policy, connected, leave all passed")
}

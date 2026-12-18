package core

// TestRealCloister runs Core against real Cloister services (access and
// bothost, precinct-cloister) instead of the fake: joining, approval, the
// policy, the instance, turns on this device, leaving, and fetching what
// the organization kept for the member to take along. It is skipped unless
// CLOISTER_E2E_ACCESS is set; e2e/d4-org-plugin.sh runs it against
// precinct-cloister's e2e environment (e2e/serve.ts there), which provides:
//
//	CLOISTER_E2E_ACCESS  access base URL (its fake WeCom signs in CLOISTER_E2E_USER)
//	CLOISTER_E2E_BOT     bothost base URL
//	CLOISTER_E2E_ADMIN   the admin token, to approve the device
//	CLOISTER_E2E_USER    the WeCom user the fake signs in

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRealCloister(t *testing.T) {
	access, bot, admin := os.Getenv("CLOISTER_E2E_ACCESS"), os.Getenv("CLOISTER_E2E_BOT"), os.Getenv("CLOISTER_E2E_ADMIN")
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
	h := newFakeHost()
	dir := t.TempDir()
	cfg := Config{DataDir: filepath.Join(dir, "cloister"), LinkFile: filepath.Join(dir, "bot-org", "org-link.json"), Version: "e2e",
		Server: access, BotURL: bot, PendingPoll: 200 * time.Millisecond, LinkPoll: 100 * time.Millisecond, ExportRetry: 100 * time.Millisecond}
	d := startFakeDaily(t, cfg.LinkFile, h)
	d.reply = answer
	c, err := New(cfg, h)
	if err != nil {
		t.Fatal(err)
	}
	c.Start()
	t.Cleanup(c.Close)
	ctx := context.Background()

	// Sign in through access's WeCom flow (its fake WeCom) back to the
	// loopback listener.
	vals, _ := json.Marshal(map[string]any{"values": map[string]any{"server_url": access, "device_name": "测试机"}})
	if err := c.UIAction(ctx, SettingsID, "join", vals); err != nil {
		t.Fatal(err)
	}
	res, err := http.Get(c.JoinURL())
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != 200 || !strings.Contains(c.Status(), "等待组织管理员批准") {
		t.Fatalf("join: %d, %s", res.StatusCode, c.Status())
	}
	t.Logf("joined: %s", c.Status())

	// The admin approves; the pending loop picks it up.
	c.mu.Lock()
	dev := c.st.DeviceID
	c.mu.Unlock()
	req, _ := http.NewRequest("POST", access+"/v1/admin/devices/"+dev+"/approve", nil)
	req.Header.Set("Authorization", "Bearer "+admin)
	if res, err := http.DefaultClient.Do(req); err != nil || res.StatusCode != 200 {
		t.Fatalf("approve: %v %v", res, err)
	}
	slow("policy applied", func() bool { return strings.Contains(h.policy(), `"_snapshot"`) })
	slow("connected", func() bool { return strings.Contains(c.Status(), "已连接") })
	slow("instance registered", func() bool { c.mu.Lock(); defer c.mu.Unlock(); return c.st.InstanceID != "" && len(c.instances) >= 2 })
	t.Logf("approved: %s; policy %s", c.Status(), h.policy())

	// Move the bot here, then talk to it: bothost sends the turn to this
	// device, daily (fake) answers over the org link, the answer fans out
	// back to every device, this one included.
	vals, _ = json.Marshal(map[string]any{"values": map[string]any{"bot_primary": "device"}})
	if err := c.UIAction(ctx, SettingsID, "bot_primary", vals); err != nil {
		t.Fatal(err)
	}
	if c.primary() != "device" {
		t.Fatalf("primary: %q", c.primary())
	}
	if err := say(ctx, c, "cm-e2e-1", "你好"); err != nil {
		t.Fatal(err)
	}
	var reply string
	slow("the reply on this device's stream", func() bool {
		h.mu.Lock()
		defer h.mu.Unlock()
		for _, it := range h.items {
			if it.Text == "收到：你好" {
				reply = it.ID
				return true
			}
		}
		return false
	})
	d.mu.Lock()
	trig := d.triggers[0]
	d.mu.Unlock()
	if trig["source"] != "org" || trig["meta"].(map[string]any)["cloisterSource"] != "client" {
		t.Fatalf("trigger at daily: %v", trig)
	}
	slow("turn closed", func() bool { c.mu.Lock(); defer c.mu.Unlock(); return len(c.st.Turns) == 0 && len(c.st.Closed) == 1 })
	// A second message gets its own turn now that the first one is closed.
	if err := say(ctx, c, "cm-e2e-2", "再见"); err != nil {
		t.Fatal(err)
	}
	slow("second reply", func() bool {
		h.mu.Lock()
		defer h.mu.Unlock()
		for _, it := range h.items {
			if it.Text == "收到：再见" {
				return true
			}
		}
		return false
	})
	t.Logf("turns ran on this device; reply item %s", reply)

	// Back to the cloud, then leave: local org data goes.
	vals, _ = json.Marshal(map[string]any{"values": map[string]any{"bot_primary": "cloud"}})
	if err := c.UIAction(ctx, SettingsID, "bot_primary", vals); err != nil {
		t.Fatal(err)
	}
	if err := c.UIAction(ctx, SettingsID, "leave", nil); err != nil {
		t.Fatal(err)
	}
	if h.policy() != "null" || c.joined() {
		t.Fatalf("after leave: %s %v", h.policy(), c.joined())
	}

	// What the organization kept for the member comes back to this device
	// (Charter ADR 0004): policy says export_then_destroy, bothost writes
	// the export after the departure, and the device trades its last
	// refresh token for it. The org_token is dead by now.
	slow("the departure export fetched", func() bool { return len(pending(c)) == 0 && len(exported(t, c)) > 0 })
	files := exported(t, c)
	saved := filepath.Join(c.cfg.DataDir, exportDirName, filepath.Dir(files[0]))
	raw, rerr := os.ReadFile(filepath.Join(saved, exportRecords))
	if rerr != nil {
		t.Fatalf("export files %v: %v", files, rerr)
	}
	var exp struct {
		OrgUserID    string `json:"org_user_id"`
		HasWorkspace bool   `json:"has_workspace"`
		Export       struct {
			Bot struct {
				Triggers []json.RawMessage `json:"triggers"`
				Outbox   []json.RawMessage `json:"outbox"`
			} `json:"bot"`
		} `json:"export"`
	}
	if err := json.Unmarshal(raw, &exp); err != nil {
		t.Fatalf("export.json: %v", err)
	}
	// Both messages said above and both answers are the member's own data.
	if user := os.Getenv("CLOISTER_E2E_USER"); exp.OrgUserID != user || len(exp.Export.Bot.Triggers) != 2 || len(exp.Export.Bot.Outbox) != 2 ||
		!strings.Contains(string(raw), "你好") || !strings.Contains(string(raw), "收到：再见") {
		t.Fatalf("export of %s: %d triggers, %d outbox messages: %.600s", exp.OrgUserID, len(exp.Export.Bot.Triggers), len(exp.Export.Bot.Outbox), raw)
	}
	if _, err := os.Stat(filepath.Join(saved, exportArchive)); exp.HasWorkspace != (err == nil) {
		t.Fatalf("has_workspace %v but the archive: %v", exp.HasWorkspace, err)
	}
	slow("the notice saying where it is", func() bool { _, text := exportNotice(h); return strings.Contains(text, saved) })
	if s := stateFile(t, c); strings.Contains(s, `"token"`) {
		t.Fatalf("the export credential is still in the state file: %s", s)
	}
	fmt.Fprintf(os.Stderr, "real Cloister: join, approve, policy, instance, device turns, leave, export fetched (%d triggers, %d messages, workspace archive %v) all passed\n",
		len(exp.Export.Bot.Triggers), len(exp.Export.Bot.Outbox), exp.HasWorkspace)
}

// say sends the bot a message as the person (the org's own channels do in
// production; cloister has no conversation view).
func say(ctx context.Context, c *Core, id, text string) error {
	return c.call(ctx, func(tok string) error { return c.client().Message(ctx, tok, id, text) })
}

package core

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func joinLinkFor(server, invite string) string {
	q := url.Values{"server": {server}}
	if invite != "" {
		q.Set("invite", invite)
	}
	return JoinLinkPrefix + "?" + q.Encode()
}

// A join link that arrives as a deep link only fills in the settings page:
// nothing is sent to Cloister and the saved address stays until the user
// confirms. Confirming joins with the link's invite code, which is never
// written to disk.
func TestJoinLinkDeepLinkAsksFirst(t *testing.T) {
	c, fc, _, _ := setup(t, Config{})
	ctx := context.Background()
	vals, _ := json.Marshal(map[string]any{"values": map[string]any{"server_url": "https://old.example.com", "device_name": "测试机"}})
	if err := c.UIAction(ctx, SettingsID, "submit", vals); err != nil {
		t.Fatal(err)
	}
	if err := c.DeepLink(ctx, joinLinkFor(fc.srv.URL+"/", "TEST-CODE")); err != nil {
		t.Fatal(err)
	}
	page := fmt.Sprint(c.Page())
	if c.joined() || !strings.Contains(page, "加入这个组织") || !strings.Contains(page, "不加入") ||
		!strings.Contains(c.Status(), fc.srv.URL) || strings.Contains(page, "old.example.com") {
		t.Fatalf("offer: joined %v, status %s, page %s", c.joined(), c.Status(), page)
	}
	c.mu.Lock()
	saved := c.st.Server
	c.mu.Unlock()
	if saved != "https://old.example.com" {
		t.Fatalf("the link changed the saved address before confirming: %s", saved)
	}
	if err := c.UIAction(ctx, SettingsID, "join_offer", nil); err != nil {
		t.Fatal(err)
	}
	c.mu.Lock()
	saved, state := c.st.Server, c.st.DeviceState
	c.mu.Unlock()
	if state != "pending" || saved != fc.srv.URL {
		t.Fatalf("after confirming: state %q server %q", state, saved)
	}
	if page := fmt.Sprint(c.Page()); strings.Contains(page, "加入这个组织") || !strings.Contains(page, "退出组织") {
		t.Fatalf("page after joining: %s", page)
	}
	filepath.WalkDir(filepath.Dir(c.cfg.DataDir), func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			if b, _ := os.ReadFile(p); strings.Contains(string(b), "TEST-CODE") {
				t.Errorf("%s holds the invite code", p)
			}
		}
		return nil
	})
}

// 「不加入」 drops the offer; the page goes back to the ways to join.
func TestJoinLinkDismiss(t *testing.T) {
	c, fc, _, _ := setup(t, Config{})
	ctx := context.Background()
	if err := c.DeepLink(ctx, joinLinkFor(fc.srv.URL, "")); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(c.Status(), "企业微信") {
		t.Fatalf("a link without a code should say it signs in with WeCom: %s", c.Status())
	}
	if err := c.UIAction(ctx, SettingsID, "join_offer_cancel", nil); err != nil {
		t.Fatal(err)
	}
	if page := fmt.Sprint(c.Page()); strings.Contains(page, "加入这个组织") || !strings.Contains(page, "join_smart") {
		t.Fatalf("page after dismissing: %s", page)
	}
	if err := c.UIAction(ctx, SettingsID, "join_offer", nil); err == nil {
		t.Fatal("confirming a dismissed offer joined")
	}
}

// A link pasted on the settings page joins at once: without a code it opens
// the WeCom sign-in at the link's address.
func TestJoinLinkPasted(t *testing.T) {
	c, fc, h, _ := setup(t, Config{})
	ctx := context.Background()
	vals, _ := json.Marshal(map[string]any{"values": map[string]any{"server_url": "", "device_name": "测试机",
		"join_link": "  " + joinLinkFor(fc.srv.URL, "") + "\n"}})
	if err := c.UIAction(ctx, SettingsID, "join_with_link", vals); err != nil {
		t.Fatal(err)
	}
	h.mu.Lock()
	opened := append([]string(nil), h.opened...)
	h.mu.Unlock()
	if c.JoinURL() == "" || len(opened) != 1 || !strings.HasPrefix(opened[0], fc.srv.URL) {
		t.Fatalf("sign-in: join url %q, opened %v", c.JoinURL(), opened)
	}
	c.cancelJoin()

	// With a code it joins by invite.
	vals, _ = json.Marshal(map[string]any{"values": map[string]any{"join_link": joinLinkFor(fc.srv.URL, "TEST-CODE")}})
	if err := c.UIAction(ctx, SettingsID, "join_with_link", vals); err != nil {
		t.Fatal(err)
	}
	if !c.joined() {
		t.Fatal("not joined")
	}
}

func TestJoinLinkRefused(t *testing.T) {
	c, fc, _, _ := setup(t, Config{})
	ctx := context.Background()
	for raw, want := range map[string]string{
		"":                                    "请粘贴",
		"https://cloister.example.com/join":   "不是 Alcove 的组织加入链接",
		JoinLinkPrefix + "?server=ftp://x":    "没有有效的组织服务地址",
		JoinLinkPrefix + "?invite=TEST-CODE":  "没有有效的组织服务地址",
		joinLinkFor(fc.srv.URL, "WRONG-CODE"): "邀请码不对",
	} {
		vals, _ := json.Marshal(map[string]any{"values": map[string]any{"join_link": raw}})
		if err := c.UIAction(ctx, SettingsID, "join_with_link", vals); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v, want %q", raw, err, want)
		}
	}
	if c.joined() {
		t.Fatal("joined with a bad link")
	}
	// Once joined, a link to the same organization is nothing to do; one to
	// another is refused.
	vals, _ := json.Marshal(map[string]any{"values": map[string]any{"device_name": "测试机", "join_link": joinLinkFor(fc.srv.URL, "TEST-CODE")}})
	if err := c.UIAction(ctx, SettingsID, "join_with_link", vals); err != nil {
		t.Fatal(err)
	}
	if err := c.DeepLink(ctx, joinLinkFor(fc.srv.URL, "TEST-CODE")); err != nil {
		t.Fatalf("same organization: %v", err)
	}
	if err := c.DeepLink(ctx, joinLinkFor("https://other.example.com", "")); err == nil || !strings.Contains(err.Error(), "先在设置里退出") {
		t.Fatalf("another organization: %v", err)
	}
	if strings.Contains(fmt.Sprint(c.Page()), "加入这个组织") {
		t.Fatal("an offer shows while joined")
	}
}

func TestJoinSmartInput(t *testing.T) {
	c, fc, h, _ := setup(t, Config{})
	ctx := context.Background()

	// 1. Bare http(s) URL starts WeCom QR join.
	vals, _ := json.Marshal(map[string]any{"values": map[string]any{"join_input": fc.srv.URL}})
	if err := c.UIAction(ctx, SettingsID, "join_smart", vals); err != nil {
		t.Fatalf("url join_smart: %v", err)
	}
	if c.JoinURL() == "" {
		t.Fatal("expected QR join URL for server address")
	}
	c.cancelJoin()

	// 2. Pasted chat message containing an alcove:// join link with invite code joins directly.
	msg := "同事发来：点这里加入组织 " + joinLinkFor(fc.srv.URL, "TEST-CODE") + " 谢谢"
	vals, _ = json.Marshal(map[string]any{"values": map[string]any{"device_name": "测试机", "join_input": msg}})
	if err := c.UIAction(ctx, SettingsID, "join_smart", vals); err != nil {
		t.Fatalf("chat message join_smart: %v", err)
	}
	if !c.joined() {
		t.Fatal("expected joined from chat message with invite link")
	}
	_ = h

	// 3. Parse unit cases: bare domain, bare invite code, empty, invalid.
	if srv, inv, err := parseJoinInput("cloister.example.com"); err != nil || srv != "https://cloister.example.com" || inv != "" {
		t.Errorf("bare domain: srv=%q inv=%q err=%v", srv, inv, err)
	}
	if srv, inv, err := parseJoinInput("localhost:8080"); err != nil || srv != "http://localhost:8080" || inv != "" {
		t.Errorf("localhost: srv=%q inv=%q err=%v", srv, inv, err)
	}
	if _, _, err := parseJoinInput("ABCD-1234-EFGH-5678"); err == nil || !strings.Contains(err.Error(), "邀请码") {
		t.Errorf("bare invite code: got %v", err)
	}
	if _, _, err := parseJoinInput("   "); err == nil {
		t.Error("empty input should fail")
	}
}

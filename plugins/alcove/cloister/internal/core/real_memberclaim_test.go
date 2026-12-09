package core

// TestRealMemberClaim: the member claim (Cloister API 1.12.0, Charter ADR
// 0012 design 8, B7) from a real Cloister to Alcove. Same environment as
// TestRealCloister; e2e/d4-org-plugin.sh runs it.
//
// Ways it could look right while being wrong, and what rules each out:
//   - a claim Alcove cannot check → the policy written to Alcove carries
//     member_claim_keys, and the claim in policy/member verifies with them;
//   - a claim for some other Alcove → it names the mesh identity hello gave;
//   - a second device of the member taking over this Alcove's membership →
//     its claim request is refused and the settings page says why, and it
//     writes no claim;
//   - an older Alcove (no mesh identity in hello) getting a claim for an
//     empty identity → it writes none;
//   - the claim outliving the membership → leaving clears policy/member.

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRealMemberClaim(t *testing.T) {
	access, bot, admin, user := os.Getenv("CLOISTER_E2E_ACCESS"), os.Getenv("CLOISTER_E2E_BOT"), os.Getenv("CLOISTER_E2E_ADMIN"), os.Getenv("CLOISTER_E2E_USER")
	if access == "" {
		t.Skip("CLOISTER_E2E_ACCESS not set")
	}
	// CI follows Cloister's main: until it has API 1.12.0 the endpoint is
	// missing (404; an existing route answers 401 without a token).
	if res, err := http.Post(access+"/v1/access/member-claim", "application/json", strings.NewReader("{}")); err == nil {
		res.Body.Close()
		if res.StatusCode == http.StatusNotFound {
			t.Skip("this Cloister has no member-claim endpoint (API < 1.12.0, precinct-cloister#74 not merged)")
		}
	}
	ctx := context.Background()
	slow := func(what string, cond func() bool) {
		t.Helper()
		for end := time.Now().Add(30 * time.Second); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
			if cond() {
				return
			}
		}
		t.Fatalf("timed out waiting for %s", what)
	}
	adminCall := func(method, path string, body, out any) int {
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
	// device joins with an invite, is approved and connects; mesh is the
	// Alcove identity its hello gives ("" for an older Alcove).
	device := func(name, meshID, meshKey string) (*Core, *fakeHost) {
		t.Helper()
		h := newFakeHost()
		dir := t.TempDir()
		cfg := Config{DataDir: filepath.Join(dir, "cloister"), LinkFile: filepath.Join(dir, "bot-org", "org-link.json"), Version: "e2e",
			Server: access, BotURL: bot, PendingPoll: 200 * time.Millisecond, LinkPoll: 100 * time.Millisecond,
			MeshDeviceID: meshID, MeshPublicKey: meshKey}
		startFakeDaily(t, cfg.LinkFile, h)
		c, err := New(cfg, h)
		if err != nil {
			t.Fatal(err)
		}
		c.Start()
		t.Cleanup(c.Close)
		var inv struct {
			Code string `json:"code"`
		}
		if st := adminCall("POST", "/v1/admin/invites", map[string]any{"org_user_id": user, "display_name": "声明成员"}, &inv); st != 201 {
			t.Fatalf("invite: %d", st)
		}
		vals, _ := json.Marshal(map[string]any{"values": map[string]any{"server_url": access, "device_name": name, "invite_code": inv.Code}})
		if err := c.UIAction(ctx, SettingsID, "join_invite", vals); err != nil {
			t.Fatalf("%s joins: %v", name, err)
		}
		c.mu.Lock()
		dev := c.st.DeviceID
		c.mu.Unlock()
		if st := adminCall("POST", "/v1/admin/devices/"+dev+"/approve", nil, nil); st != 200 {
			t.Fatalf("approve %s: %d", name, st)
		}
		slow(name+" connected", func() bool { return strings.Contains(c.Status(), "已连接") })
		return c, h
	}
	member := func(h *fakeHost) string {
		h.mu.Lock()
		defer h.mu.Unlock()
		return string(h.settings[MemberNS])
	}
	pub, _, _ := ed25519.GenerateKey(rand.Reader)
	meshKey := base64.StdEncoding.EncodeToString(pub)

	c1, h1 := device("笔记本", "mesh-e2e-laptop", meshKey)
	slow("the member claim in policy/member", func() bool { return strings.Contains(member(h1), `"claim"`) })
	var pol struct {
		Snapshot struct {
			OrgID     string   `json:"org_id"`
			OrgUserID string   `json:"org_user_id"`
			Keys      []string `json:"member_claim_keys"`
		} `json:"_snapshot"`
	}
	var mine struct {
		Claim        string    `json:"claim"`
		ExpiresAt    time.Time `json:"expires_at"`
		OrgID        string    `json:"org_id"`
		MeshDeviceID string    `json:"mesh_device_id"`
	}
	json.Unmarshal([]byte(h1.policy()), &pol)
	json.Unmarshal([]byte(member(h1)), &mine)
	if len(pol.Snapshot.Keys) == 0 {
		t.Fatalf("the policy written to Alcove has no member_claim_keys: %s", h1.policy())
	}
	parts := strings.Split(mine.Claim, ".")
	if len(parts) != 3 || parts[0] != "mc1" {
		t.Fatalf("claim %q", mine.Claim)
	}
	sig, _ := base64.RawURLEncoding.DecodeString(parts[2])
	verified := false
	for _, k := range pol.Snapshot.Keys {
		raw, _ := base64.StdEncoding.DecodeString(k)
		verified = verified || (len(raw) == ed25519.PublicKeySize && ed25519.Verify(raw, []byte("precinct-member-claim/1."+parts[1]), sig))
	}
	body, _ := base64.RawURLEncoding.DecodeString(parts[1])
	var said struct {
		OrgID, OrgUserID, MeshDeviceID, MeshPublicKey string
		Exp                                           int64
	}
	json.Unmarshal(body, &struct {
		OrgID         *string `json:"org_id"`
		OrgUserID     *string `json:"org_user_id"`
		MeshDeviceID  *string `json:"mesh_device_id"`
		MeshPublicKey *string `json:"mesh_public_key"`
		Exp           *int64  `json:"exp"`
	}{&said.OrgID, &said.OrgUserID, &said.MeshDeviceID, &said.MeshPublicKey, &said.Exp})
	switch {
	case !verified:
		t.Fatal("the claim does not verify with the policy's member_claim_keys")
	case said.OrgID != pol.Snapshot.OrgID || said.OrgUserID != user || said.OrgUserID != pol.Snapshot.OrgUserID:
		t.Fatalf("claim says %+v, policy %+v", said, pol.Snapshot)
	case said.MeshDeviceID != "mesh-e2e-laptop" || said.MeshPublicKey != meshKey || mine.MeshDeviceID != "mesh-e2e-laptop" || mine.OrgID != said.OrgID:
		t.Fatalf("claim for %s/%s, written for %s", said.MeshDeviceID, said.MeshPublicKey, mine.MeshDeviceID)
	case !mine.ExpiresAt.Equal(time.Unix(said.Exp, 0)) || time.Until(mine.ExpiresAt) < time.Hour:
		t.Fatalf("expires_at %s, exp %d", mine.ExpiresAt, said.Exp)
	}

	// A second device of the member claiming the laptop's Alcove.
	c2, h2 := device("台式机", "mesh-e2e-laptop", meshKey)
	c2.syncClaim(ctx)
	if why := c2.Status(); member(h2) != "" || !strings.Contains(why, "绑定的是另一个 Alcove") {
		t.Fatalf("second device: claim %q, status %q", member(h2), why)
	}

	// An older Alcove: no mesh identity, no claim.
	c3, h3 := device("旧版", "", "")
	c3.syncClaim(ctx)
	if m := member(h3); m != "" {
		t.Fatalf("an Alcove without a mesh identity got %s", m)
	}

	if err := c1.UIAction(ctx, SettingsID, "leave", nil); err != nil {
		t.Fatal(err)
	}
	if m := member(h1); m != "null" {
		t.Fatalf("policy/member after leaving: %q", m)
	}
	t.Logf("real Cloister: member claim verifies with the policy's keys and names the mesh identity; a second device is refused it; an older Alcove gets none; leaving clears it")
}

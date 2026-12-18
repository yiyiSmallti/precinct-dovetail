package core

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	alcove "github.com/yiyiSmallti/precinct-dovetail/sdk/alcove-plugin-go"
)

// meshHost is a fakeHost with Alcove's mesh capability.
type meshHost struct {
	*fakeHost
	mu    sync.Mutex
	peers []alcove.MeshPeer
	sent  []meshMsg
	reply func(deviceID string, m meshMsg) any
}

func (m *meshHost) MeshPeers(context.Context) ([]alcove.MeshPeer, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]alcove.MeshPeer(nil), m.peers...), nil
}

func (m *meshHost) MeshSend(_ context.Context, id string, payload any) (json.RawMessage, error) {
	b, _ := json.Marshal(payload)
	var msg meshMsg
	json.Unmarshal(b, &msg)
	m.mu.Lock()
	m.sent = append(m.sent, msg)
	r := m.reply
	m.mu.Unlock()
	return json.Marshal(r(id, msg))
}

// enrollCloister adds the API 1.15.0 endpoints to the fake Cloister.
type enrollCloister struct {
	*fakeCloister
	enrollments []map[string]any
	enrollJoins []map[string]any
	forgeBusy   int // forge-credential answers 409 this many times first
	forgeCalls  int
}

func withEnroll(fc *fakeCloister) *enrollCloister {
	e := &enrollCloister{fakeCloister: fc}
	var h http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authed := func() bool { return r.Header.Get("Authorization") == "Bearer "+fc.token() && fc.approved }
		switch r.URL.Path {
		case "/v1/access/device-enrollments":
			var body map[string]any
			json.NewDecoder(r.Body).Decode(&body)
			fc.mu.Lock()
			defer fc.mu.Unlock()
			if !authed() {
				apiErr(w, 401, "unauthorized", false)
				return
			}
			e.enrollments = append(e.enrollments, body)
			writeJSON(w, 201, map[string]any{"enrollment_code": "enr_ok", "expires_at": time.Now().Add(10 * time.Minute).UTC().Format(time.RFC3339)})
			return
		case "/v1/access/forge-credential":
			fc.mu.Lock()
			defer fc.mu.Unlock()
			if !authed() {
				apiErr(w, 401, "unauthorized", false)
				return
			}
			e.forgeCalls++
			if e.forgeCalls <= e.forgeBusy {
				apiErr(w, 409, "forge_not_ready", false)
				return
			}
			writeJSON(w, 200, map[string]any{"base_url": "https://git.example.com", "login": "zhangsan", "token": "tok-1"})
			return
		case "/v1/access/join":
			var body map[string]any
			json.NewDecoder(r.Body).Decode(&body)
			if _, ok := body["enrollment_code"]; ok {
				fc.mu.Lock()
				defer fc.mu.Unlock()
				mesh, _ := body["mesh"].(map[string]any)
				if body["enrollment_code"] != "enr_ok" || mesh["device_id"] != "mesh-me" || mesh["public_key"] != "pk-me" {
					apiErr(w, 401, "unauthorized", false)
					return
				}
				e.enrollJoins = append(e.enrollJoins, body)
				fc.approved = true
				writeJSON(w, 200, fc.grant())
				return
			}
			b, _ := json.Marshal(body)
			r.Body = http.NoBody
			r2 := r.Clone(r.Context())
			r2.Body = ioNop(b)
			fc.serve(w, r2)
			return
		}
		fc.serve(w, r)
	})
	fc.handler.Store(&h)
	return e
}

func setupMesh(t *testing.T, cfg Config) (*Core, *enrollCloister, *meshHost) {
	t.Helper()
	fc := newFakeCloister(t)
	ec := withEnroll(fc)
	h := &meshHost{fakeHost: newFakeHost()}
	dir := t.TempDir()
	cfg.DataDir, cfg.LinkFile = filepath.Join(dir, "cloister"), filepath.Join(dir, "bot-org", "org-link.json")
	cfg.Server, cfg.Version = fc.srv.URL, "test"
	cfg.PendingPoll, cfg.LinkPoll = 20*time.Millisecond, 20*time.Millisecond
	cfg.Reconnect, cfg.LinkStartPoll, cfg.ProjectTaskPoll = 20*time.Millisecond, 20*time.Millisecond, 20*time.Millisecond
	cfg.ForgeRetry = 20 * time.Millisecond
	startFakeDaily(t, cfg.LinkFile, h.fakeHost)
	c, err := New(cfg, h)
	if err != nil {
		t.Fatal(err)
	}
	c.Start()
	t.Cleanup(c.Close)
	return c, ec, h
}

func joinByInvite(t *testing.T, c *Core, fc *fakeCloister) {
	t.Helper()
	fc.with(func() { fc.approved = true })
	vals, _ := json.Marshal(map[string]any{"values": map[string]any{"server_url": fc.srv.URL, "device_name": "测试机", "invite_code": "TEST-CODE"}})
	if err := c.UIAction(context.Background(), SettingsID, "join_invite", vals); err != nil {
		t.Fatal(err)
	}
}

// An approved device lists the member's other devices and has an online
// one join: it opens an enrollment code for the peer's mesh identity and
// sends it over the mesh.
func TestEnrollSendsCodeToPeer(t *testing.T) {
	c, ec, h := setupMesh(t, Config{Mesh: true})
	h.peers = []alcove.MeshPeer{
		{DeviceID: "p1", Name: "笔记本", PublicKey: "pk1", Online: true},
		{DeviceID: "p2", Name: "台式机", PublicKey: "pk2", Online: false},
	}
	h.reply = func(id string, m meshMsg) any {
		if m.Type == MeshStatus {
			return meshReply{OK: true}
		}
		return meshReply{OK: true, DeviceState: "approved"}
	}
	joinByInvite(t, c, ec.fakeCloister)
	eventually(t, "the other devices listed", func() bool {
		p := fmt.Sprint(c.Page())
		return strings.Contains(p, "我的其他设备") && strings.Contains(p, "enroll:p1") && strings.Contains(p, "离线")
	})
	if err := c.UIAction(context.Background(), SettingsID, "enroll:p1", nil); err != nil {
		t.Fatal(err)
	}
	ec.with(func() {
		if len(ec.enrollments) != 1 || ec.enrollments[0]["mesh_device_id"] != "p1" || ec.enrollments[0]["mesh_public_key"] != "pk1" || ec.enrollments[0]["name"] != "笔记本" {
			t.Errorf("enrollments: %v", ec.enrollments)
		}
	})
	h.mu.Lock()
	var got *meshMsg
	for i := range h.sent {
		if h.sent[i].Type == MeshEnroll {
			got = &h.sent[i]
		}
	}
	h.mu.Unlock()
	if got == nil || got.EnrollmentCode != "enr_ok" || got.OrgID != "org_t" || got.Server != ec.srv.URL {
		t.Fatalf("sent: %+v", got)
	}
	if p := fmt.Sprint(c.Page()); !strings.Contains(p, "已在组织里") || !strings.Contains(p, "已加入") {
		t.Fatalf("page after enrolling: %s", p)
	}
}

// The peer joins with the enrollment code and its own mesh identity, and
// is approved at once; a second message changes nothing, one for another
// organisation is refused.
func TestEnrollReceiveJoins(t *testing.T) {
	c, ec, _ := setupMesh(t, Config{Mesh: true, MeshDeviceID: "mesh-me", MeshPublicKey: "pk-me"})
	ctx := context.Background()
	vals, _ := json.Marshal(map[string]any{"values": map[string]any{"device_name": "测试机"}})
	if err := c.UIAction(ctx, SettingsID, "submit", vals); err != nil {
		t.Fatal(err)
	}
	ask := func(m meshMsg) meshReply {
		t.Helper()
		b, _ := json.Marshal(m)
		out, err := c.MeshMessage(ctx, alcove.MeshFrom{DeviceID: "p0"}, b)
		if err != nil {
			t.Fatal(err)
		}
		return out.(meshReply)
	}
	if r := ask(meshMsg{Type: MeshStatus}); r.Joined {
		t.Fatalf("status before: %+v", r)
	}
	if r := ask(meshMsg{Type: MeshEnroll, Server: ec.srv.URL, OrgID: "org_t", EnrollmentCode: "enr_bad"}); r.OK || !strings.Contains(r.Error, "登记码") {
		t.Fatalf("bad code: %+v", r)
	}
	r := ask(meshMsg{Type: MeshEnroll, Server: ec.srv.URL + "/", OrgID: "org_t", EnrollmentCode: "enr_ok"})
	if !r.OK || r.DeviceState != "approved" {
		t.Fatalf("enroll: %+v", r)
	}
	c.mu.Lock()
	server, state := c.st.Server, c.st.DeviceState
	c.mu.Unlock()
	if server != ec.srv.URL || state != "approved" {
		t.Fatalf("state: %q %q", server, state)
	}
	ec.with(func() {
		dev, _ := ec.enrollJoins[0]["device"].(map[string]any)
		if len(ec.enrollJoins) != 1 || dev["name"] != "测试机" {
			t.Errorf("joins: %v", ec.enrollJoins)
		}
	})
	if r := ask(meshMsg{Type: MeshEnroll, Server: ec.srv.URL, OrgID: "org_t", EnrollmentCode: "enr_ok"}); !r.OK || !r.Already {
		t.Fatalf("again: %+v", r)
	}
	if r := ask(meshMsg{Type: MeshEnroll, Server: ec.srv.URL, OrgID: "org_other", EnrollmentCode: "enr_ok"}); r.OK {
		t.Fatalf("other org: %+v", r)
	}
	if r := ask(meshMsg{Type: MeshStatus}); !r.Joined || r.OrgID != "org_t" {
		t.Fatalf("status after: %+v", r)
	}
}

// Once approved the device fetches its Gitea token, trying again while
// Cloister answers forge_not_ready, and git gets it only for the
// organisation's Gitea.
func TestForgeCredentialRetries(t *testing.T) {
	c, ec, _ := setupMesh(t, Config{})
	ec.with(func() { ec.forgeBusy = 2 })
	joinByInvite(t, c, ec.fakeCloister)
	eventually(t, "Gitea token", func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.st.Forge != nil && c.st.Forge.Login == "zhangsan"
	})
	ec.with(func() {
		if ec.forgeCalls != 3 {
			t.Errorf("forge calls %d, want 3", ec.forgeCalls)
		}
	})
	if !strings.Contains(c.Status(), "Gitea 账号：zhangsan") {
		t.Fatalf("status: %s", c.Status())
	}
	env := strings.Join(c.forgeGitEnv(context.Background(), "https://git.example.com/org/repo.git"), "\n")
	if !strings.Contains(env, "GIT_CONFIG_KEY_0=http.https://git.example.com/.extraHeader") || !strings.Contains(env, "Authorization: Basic ") {
		t.Fatalf("git env: %s", env)
	}
	if e := c.forgeGitEnv(context.Background(), "https://github.com/org/repo.git"); e != nil {
		t.Fatalf("token offered to another host: %v", e)
	}
}

func ioNop(b []byte) io.ReadCloser { return io.NopCloser(bytes.NewReader(b)) }

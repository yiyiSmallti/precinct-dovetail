package core

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	alcove "github.com/yiyiSmallti/precinct-dovetail/sdk/alcove-plugin-go"

	"github.com/yiyiSmallti/precinct-dovetail/plugins/alcove/cloister/internal/cloister"
)

// The member's other devices (Cloister API 1.15.0): once one Alcove is an
// approved device, the member's other full-trust paired Alcoves (Alcove's
// mesh capability) join from its settings page without an invite. This
// device opens an enrollment code bound to the peer's mesh identity and
// hands it over mesh.send; the peer joins with it and is approved at once.

// MeshHost is what core needs from Alcove's mesh capability
// (*alcoveplugin.Host has it). A host without it gets no 「我的其他设备」.
type MeshHost interface {
	MeshPeers(ctx context.Context) ([]alcove.MeshPeer, error)
	MeshSend(ctx context.Context, deviceID string, payload any) (json.RawMessage, error)
}

// Mesh message types this plugin sends to itself on the member's devices.
const (
	MeshEnroll = "cloister.enroll"
	MeshStatus = "cloister.status"
)

// meshMsg is a mesh.send payload.
type meshMsg struct {
	Type           string `json:"type"`
	Server         string `json:"server,omitempty"`
	OrgID          string `json:"org_id,omitempty"`
	EnrollmentCode string `json:"enrollment_code,omitempty"`
}

// meshReply is what a peer answers.
type meshReply struct {
	OK          bool   `json:"ok"`
	Already     bool   `json:"already,omitempty"`
	DeviceState string `json:"device_state,omitempty"`
	Error       string `json:"error,omitempty"`
	Joined      bool   `json:"joined,omitempty"`
	OrgID       string `json:"org_id,omitempty"`
}

// peerView is what the settings page knows of one peer.
type peerView struct {
	member bool   // in this organisation already
	busy   bool   // an enrollment is running
	status string // last result shown
}

func (c *Core) meshHost() MeshHost {
	if !c.cfg.Mesh {
		return nil
	}
	m, _ := c.h.(MeshHost)
	return m
}

// refreshPeers lists the member's other devices and asks the online ones
// whether they are in the organisation already.
func (c *Core) refreshPeers(ctx context.Context) {
	m := c.meshHost()
	c.mu.Lock()
	approved, org := c.st.DeviceState == "approved", c.st.OrgID
	c.mu.Unlock()
	if m == nil || !approved {
		return
	}
	pctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	peers, err := m.MeshPeers(pctx)
	if err != nil {
		c.logf("warn", "listing the other devices: %v", err)
		return
	}
	member := map[string]bool{}
	for _, p := range peers {
		if !p.Online {
			continue
		}
		raw, err := m.MeshSend(pctx, p.DeviceID, meshMsg{Type: MeshStatus})
		var r meshReply
		if err == nil && json.Unmarshal(raw, &r) == nil && r.Joined && r.OrgID == org {
			member[p.DeviceID] = true
		}
	}
	sort.Slice(peers, func(i, j int) bool { return peers[i].Name < peers[j].Name })
	c.mu.Lock()
	if c.peerViews == nil {
		c.peerViews = map[string]*peerView{}
	}
	for _, p := range peers {
		v := c.peerViews[p.DeviceID]
		if v == nil {
			v = &peerView{}
			c.peerViews[p.DeviceID] = v
		}
		if p.Online {
			v.member = member[p.DeviceID]
		}
	}
	c.peers = peers
	c.mu.Unlock()
	c.refreshUI()
}

// enroll has the peer deviceID join this device's organisation.
func (c *Core) enroll(ctx context.Context, deviceID string) error {
	m := c.meshHost()
	if m == nil {
		return errors.New("这个版本的 Alcove 不支持在设备之间传消息，请先升级 Alcove")
	}
	c.mu.Lock()
	var peer *alcove.MeshPeer
	for i := range c.peers {
		if c.peers[i].DeviceID == deviceID {
			peer = &c.peers[i]
		}
	}
	server, org, approved := c.st.Server, c.st.OrgID, c.st.DeviceState == "approved"
	v := c.peerViews[deviceID]
	if peer == nil || v == nil || !approved {
		c.mu.Unlock()
		return errors.New("找不到这台设备，请刷新后再试")
	}
	p := *peer
	if v.busy {
		c.mu.Unlock()
		return nil
	}
	v.busy, v.status = true, "加入中…"
	c.mu.Unlock()
	c.refreshUI()
	status, member := c.enrollPeer(ctx, m, p, server, org)
	c.mu.Lock()
	v.busy, v.status = false, status
	if member {
		v.member = true
	}
	c.mu.Unlock()
	c.refreshUI()
	return nil
}

// enrollPeer opens the enrollment code and sends it; it returns the status
// line for the peer and whether it is in the organisation now.
func (c *Core) enrollPeer(ctx context.Context, m MeshHost, p alcove.MeshPeer, server, org string) (string, bool) {
	var e cloister.Enrollment
	err := c.call(ctx, func(tok string) error {
		var err error
		e, err = c.client().DeviceEnrollment(ctx, tok, p.DeviceID, p.PublicKey, p.Name)
		return err
	})
	switch {
	case cloister.Code(err) == "mesh_binding_conflict":
		return "已加入：它已经是组织里的设备", true
	case cloister.Status(err) == http.StatusNotFound:
		return "失败：组织服务还不支持为其他设备担保（需要连廊 1.15.0）", false
	case err != nil:
		return "失败：" + err.Error(), false
	}
	sctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	raw, err := m.MeshSend(sctx, p.DeviceID, meshMsg{Type: MeshEnroll, Server: server, OrgID: org, EnrollmentCode: e.EnrollmentCode})
	if err != nil {
		return "失败：联系不上这台设备（" + err.Error() + "）", false
	}
	var r meshReply
	if err := json.Unmarshal(raw, &r); err != nil {
		return "失败：这台设备的组织插件没有回应（可能版本太旧）", false
	}
	if !r.OK {
		return "失败：" + r.Error, false
	}
	return "已加入", true
}

// MeshMessage is a mesh.message from this plugin on another of the
// member's devices; the result is its reply.
func (c *Core) MeshMessage(ctx context.Context, from alcove.MeshFrom, payload json.RawMessage) (any, error) {
	var m meshMsg
	if err := json.Unmarshal(payload, &m); err != nil {
		return nil, fmt.Errorf("mesh message: %w", err)
	}
	switch m.Type {
	case MeshStatus:
		c.mu.Lock()
		defer c.mu.Unlock()
		return meshReply{OK: true, Joined: c.inOrgLocked(), OrgID: c.st.OrgID, DeviceState: c.st.DeviceState}, nil
	case MeshEnroll:
		r, err := c.joinEnrollment(ctx, m)
		if err != nil {
			return meshReply{Error: err.Error()}, nil
		}
		return r, nil
	}
	return nil, fmt.Errorf("unknown mesh message type %q", m.Type)
}

// joinEnrollment joins the organisation another of the member's devices
// vouched for.
func (c *Core) joinEnrollment(ctx context.Context, m meshMsg) (meshReply, error) {
	server := strings.TrimRight(strings.TrimSpace(m.Server), "/")
	if u, err := url.Parse(server); err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return meshReply{}, fmt.Errorf("组织服务地址 %q 不是 http(s) 地址", m.Server)
	}
	if m.EnrollmentCode == "" {
		return meshReply{}, errors.New("没有登记码")
	}
	dev, key := c.cfg.MeshDeviceID, c.cfg.MeshPublicKey
	if dev == "" || key == "" {
		return meshReply{}, errors.New("这台电脑的 Alcove 太旧，没有设备身份；请先升级 Alcove")
	}
	c.mu.Lock()
	switch {
	case c.inOrgLocked() && c.st.OrgID == m.OrgID:
		state := c.st.DeviceState
		c.mu.Unlock()
		return meshReply{OK: true, Already: true, DeviceState: state}, nil
	case c.inOrgLocked():
		c.mu.Unlock()
		return meshReply{}, errors.New("这台电脑已经加入了另一个组织，要先在它的设置里退出")
	}
	c.st.Server = server
	name := c.st.DeviceName
	err := c.save()
	c.mu.Unlock()
	if err != nil {
		return meshReply{}, err
	}
	g, err := c.client().JoinEnrollment(ctx, m.EnrollmentCode, cloister.MeshIdentity{DeviceID: dev, PublicKey: key}, deviceInfo(name, c.cfg.Version))
	if err != nil {
		c.refreshUI()
		if cloister.Status(err) == http.StatusUnauthorized {
			return meshReply{}, errors.New("登记码无效或已过期，请再点一次「加入组织」")
		}
		return meshReply{}, err
	}
	c.mu.Lock()
	if c.inOrgLocked() {
		c.mu.Unlock()
		return meshReply{OK: true, Already: true, DeviceState: c.st.DeviceState}, nil
	}
	j := c.join
	c.join, c.offer = nil, nil
	err = c.adoptGrantLocked(g)
	state := c.st.DeviceState
	c.mu.Unlock()
	if j != nil {
		go j.close()
	}
	if err := c.afterJoin(err); err != nil {
		return meshReply{}, err
	}
	return meshReply{OK: true, DeviceState: state}, nil
}

// peersSection is the settings page's 「我的其他设备」; the caller holds mu.
func (c *Core) peersSection() map[string]any {
	fields := []map[string]any{}
	for _, p := range c.peers {
		v := c.peerViews[p.DeviceID]
		name := p.Name
		if name == "" {
			name = p.DeviceID
		}
		f := map[string]any{"id": "enroll:" + p.DeviceID, "type": "button", "label": "加入组织：「" + name + "」"}
		help := ""
		switch {
		case v != nil && v.member:
			f["label"], f["disabled"] = "「"+name+"」已在组织里", true
		case v != nil && v.busy:
			f["disabled"] = true
		case !p.Online:
			f["disabled"] = true
			help = "离线：打开那台电脑上的 Alcove 后再试"
		default:
			f["style"] = "primary"
		}
		if v != nil && v.status != "" {
			help = strings.TrimPrefix(help+"；"+v.status, "；")
		}
		if help != "" {
			f["help"] = help
		}
		fields = append(fields, f)
	}
	fields = append(fields, map[string]any{"id": "peers_refresh", "type": "button", "label": "刷新设备列表"})
	desc := "你在 Alcove 里配对过、完全信任的其他电脑。点「加入组织」就由本机担保它加入，不用邀请码，也不用管理员再批准。"
	if len(c.peers) == 0 {
		desc = "没有找到你配对过、完全信任的其他电脑。在 Alcove 里配对后点「刷新设备列表」。"
	}
	return map[string]any{"title": "我的其他设备", "description": desc, "fields": fields}
}

// ---------- Gitea ----------

// Forge is the member's Gitea access as issued to this device.
type Forge struct {
	cloister.ForgeCredential
	DeviceID string `json:"device_id"`
}

// syncForge fetches this device's Gitea token once it is approved and has
// none; 409 forge_not_ready and 502 forge_unavailable try again in
// ForgeRetry, 404 (no Gitea yet) in ForgeIdleRetry and on policy.updated, so
// a device gets its token without a restart once the organisation turns
// Gitea on.
func (c *Core) syncForge(ctx context.Context) {
	c.forgeMu.Lock()
	defer c.forgeMu.Unlock()
	c.mu.Lock()
	device, approved, have := c.st.DeviceID, c.st.DeviceState == "approved", c.st.Forge
	c.mu.Unlock()
	if !approved || (have != nil && have.DeviceID == device) {
		return
	}
	var f cloister.ForgeCredential
	err := c.call(ctx, func(tok string) error {
		var err error
		f, err = c.client().ForgeCredential(ctx, tok)
		return err
	})
	switch {
	case err == nil:
	case cloister.Status(err) == http.StatusNotFound:
		c.idleForge()
		return
	case cloister.Status(err) == http.StatusConflict, cloister.Status(err) == http.StatusBadGateway, cloister.Status(err) == 0:
		c.logf("info", "Gitea credential not ready yet: %v", err)
		c.retryForge()
		return
	default:
		c.logf("warn", "Gitea credential: %v", err)
		return
	}
	c.mu.Lock()
	if c.st.DeviceID != device || c.st.DeviceState != "approved" {
		c.mu.Unlock()
		return
	}
	c.st.Forge = &Forge{ForgeCredential: f, DeviceID: device}
	c.save()
	c.mu.Unlock()
	c.refreshUI()
}

func (c *Core) retryForge() {
	time.AfterFunc(c.cfg.ForgeRetry, func() {
		if ctx := c.ctx; ctx != nil && ctx.Err() == nil {
			c.spawn(func() { c.syncForge(ctx) })
		}
	})
}

// idleForge asks again in ForgeIdleRetry, once however often it is called.
func (c *Core) idleForge() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.forgeIdle != nil {
		c.forgeIdle.Stop()
	}
	c.forgeIdle = time.AfterFunc(c.cfg.ForgeIdleRetry, func() {
		if ctx := c.ctx; ctx != nil && ctx.Err() == nil {
			c.spawn(func() { c.syncForge(ctx) })
		}
	})
}

// forgeGitEnv is the environment that has git send the member's Gitea
// token to the organisation's Gitea (only to remote URLs under its
// address), through GIT_CONFIG_* so it is not on the command line.
func (c *Core) forgeGitEnv(remote string) []string {
	c.mu.Lock()
	f := c.st.Forge
	c.mu.Unlock()
	if f == nil || f.BaseURL == "" || f.Token == "" {
		return nil
	}
	base := strings.TrimRight(f.BaseURL, "/") + "/"
	if !strings.HasPrefix(remote, base) {
		return nil
	}
	auth := base64.StdEncoding.EncodeToString([]byte(f.Login + ":" + f.Token))
	return []string{"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=http." + base + ".extraHeader", "GIT_CONFIG_VALUE_0=Authorization: Basic " + auth}
}

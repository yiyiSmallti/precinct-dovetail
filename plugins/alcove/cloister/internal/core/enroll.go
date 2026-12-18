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

// forgeRenewBefore is how long before an OAuth token expires this device
// asks for the next one.
const forgeRenewBefore = 5 * time.Minute

// current says whether f is this device's and still good for a push.
func (f *Forge) current(device string, now time.Time) bool {
	return f != nil && f.DeviceID == device && f.Token != "" && (f.ExpiresAt.IsZero() || now.Add(forgeRenewBefore).Before(f.ExpiresAt))
}

// forgeNeed is what has to happen before this device gets a Gitea
// credential: the member binds an account (409 forge_binding_required, API
// 1.16.0), or a site administrator lets the account write (403
// forge_write_denied, reason "write_denied", detail Cloister's message).
type forgeNeed struct {
	reason             string
	canBind, canCreate bool
	detail             string
}

// syncForge fetches this device's Gitea credential once it is approved and
// holds none that is current (or always, with force: forge.updated). 409
// forge_not_ready and 502 forge_unavailable try again in ForgeRetry; 404
// (no Gitea yet) and 409 forge_binding_required (the member has to bind
// their account or ask for one, which the settings page offers) try again
// in ForgeIdleRetry.
func (c *Core) syncForge(ctx context.Context, force bool) {
	c.forgeMu.Lock()
	defer c.forgeMu.Unlock()
	c.mu.Lock()
	device, approved, have := c.st.DeviceID, c.st.DeviceState == "approved", c.st.Forge
	c.mu.Unlock()
	if !approved || (!force && have.current(device, time.Now())) {
		return
	}
	var f cloister.ForgeCredential
	err := c.call(ctx, func(tok string) error {
		var err error
		f, err = c.client().ForgeCredential(ctx, tok)
		return err
	})
	var need *forgeNeed
	var e *cloister.Error
	switch {
	case err == nil:
	case cloister.Code(err) == "forge_binding_required" && errors.As(err, &e):
		need = &forgeNeed{reason: e.Reason, canBind: e.CanBind, canCreate: e.CanCreate}
		c.logf("info", "Gitea credential: the member has to bind their account (%s)", e.Reason)
	case cloister.Code(err) == "forge_write_denied" && errors.As(err, &e):
		// Gitea's site policy keeps the account from writing; only a site
		// administrator can change that, so ask again now and then.
		need = &forgeNeed{reason: "write_denied", detail: e.Message}
		c.logf("warn", "Gitea credential: %v", err)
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
	if need != nil {
		// A token this device holds may still work for a while (an account
		// whose password the member changed keeps its device tokens); one
		// that ran out does not.
		if have != nil && !have.ExpiresAt.IsZero() && !time.Now().Before(have.ExpiresAt) {
			c.st.Forge = nil
			c.save()
		}
		c.forgeNeed = need
		c.mu.Unlock()
		c.idleForge()
		c.refreshUI()
		return
	}
	c.st.Forge = &Forge{ForgeCredential: f, DeviceID: device}
	c.forgeNeed, c.forgeBind = nil, nil
	c.save()
	c.mu.Unlock()
	c.refreshUI()
}

func (c *Core) retryForge() {
	time.AfterFunc(c.cfg.ForgeRetry, func() {
		if ctx := c.ctx; ctx != nil && ctx.Err() == nil {
			c.spawn(func() { c.syncForge(ctx, false) })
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
			c.spawn(func() { c.syncForge(ctx, false) })
		}
	})
}

// startForgeBinding opens Gitea's authorization page for the member's own
// account in the browser (API 1.16.0); the settings page shows the link
// too. Cloister's page asks the member to confirm; then forge.updated comes.
func (c *Core) startForgeBinding(ctx context.Context) error {
	var b cloister.ForgeBinding
	err := c.call(ctx, func(tok string) error {
		var err error
		b, err = c.client().StartForgeBinding(ctx, tok)
		return err
	})
	if cloister.Status(err) == http.StatusNotFound {
		return errors.New("这个组织没有开启绑定已有的 Gitea 账号，请联系组织管理员")
	}
	if err != nil {
		return fmt.Errorf("没能开始绑定 Gitea 账号：%w", err)
	}
	c.mu.Lock()
	c.forgeBind = &b
	c.mu.Unlock()
	c.refreshUI()
	c.openForgeBinding()
	return nil
}

// openForgeBinding opens the authorization page of the binding in progress.
func (c *Core) openForgeBinding() {
	c.mu.Lock()
	b := c.forgeBind
	c.mu.Unlock()
	if b == nil || c.cfg.OpenURL == nil {
		return
	}
	if err := c.cfg.OpenURL(b.URL); err != nil {
		c.logf("warn", "opening the Gitea authorization page: %v", err)
	}
}

// requestForgeAccount has Cloister make the member a Gitea account of their
// own, then fetches its credential.
func (c *Core) requestForgeAccount(ctx context.Context) error {
	err := c.call(ctx, func(tok string) error { return c.client().ForgeAccount(ctx, tok) })
	if err != nil {
		return fmt.Errorf("没能开 Gitea 账号：%w", err)
	}
	c.syncForge(ctx, true)
	return nil
}

// forgeTextLocked is the settings page's line about Gitea. The caller holds mu.
func (c *Core) forgeTextLocked(now time.Time) string {
	st := c.st
	if b := c.forgeBind; b != nil && now.Before(b.ExpiresAt) {
		return fmt.Sprintf("Gitea：授权页已在浏览器打开（%s 前有效）。在 Gitea 登录你自己的账号、同意授权，再在连廊的页面上点「确认绑定」。没有打开的话，把这个地址复制到浏览器：%s",
			b.ExpiresAt.Local().Format("15:04"), b.URL)
	}
	if n := c.forgeNeed; n != nil {
		if n.reason == "write_denied" {
			return "Gitea：站点不让你的 Gitea 账号写入，这台设备拿不到令牌，也推送不了。请组织管理员找 Gitea 站点管理员放行这个账号（定制了写名单的 Gitea 要把账号的 UID 加进名单）。连廊每 30 分钟再试一次。详情：" + n.detail
		}
		var s string
		switch n.reason {
		case "name_taken":
			s = "Gitea 上已经有和你同名的账号。是你自己的，就点「用我的 Gitea 账号授权」；不是你的，点「我没有 Gitea 账号，帮我开一个」。"
		case "expired":
			s = "你的 Gitea 授权已失效（可能在 Gitea 里撤销了），请重新授权。"
		case "password_changed":
			s = "你在 Gitea 里改过这个账号的密码，连廊不会去重设它。请点「用我的 Gitea 账号授权」，改用授权的方式。"
		case "no_secret":
			s = "连廊没有保存你 Gitea 账号的凭据，请点「用我的 Gitea 账号授权」。"
		default:
			s = "你还没有绑定 Gitea 账号。点「用我的 Gitea 账号授权」，在浏览器里登录你的 Gitea 账号并确认。"
		}
		if !n.canBind && !n.canCreate {
			s = "这台设备还拿不到 Gitea 凭据，请联系组织管理员（这个组织没有开启绑定已有账号）。"
		}
		return "Gitea：" + s
	}
	if st.Forge != nil && st.Forge.Login != "" {
		return "Gitea 账号：" + st.Forge.Login + "。"
	}
	return ""
}

// forgeFieldsLocked are the settings page's Gitea buttons. The caller holds mu.
func (c *Core) forgeFieldsLocked(now time.Time) []map[string]any {
	var out []map[string]any
	if b := c.forgeBind; b != nil && now.Before(b.ExpiresAt) {
		out = append(out, map[string]any{"id": "forge_bind_open", "type": "button", "label": "重新打开 Gitea 授权页"})
	}
	if n := c.forgeNeed; n != nil {
		if n.canBind {
			out = append(out, map[string]any{"id": "forge_bind", "type": "button", "label": "用我的 Gitea 账号授权", "style": "primary",
				"help": "在浏览器里用你自己的 Gitea 账号授权；连廊不会要你的密码，也不会改它"})
		}
		if n.canCreate {
			out = append(out, map[string]any{"id": "forge_create", "type": "button", "label": "我没有 Gitea 账号，帮我开一个"})
		}
		return out
	}
	if f := c.st.Forge; f != nil && f.Kind == "provisioned" {
		out = append(out, map[string]any{"id": "forge_bind", "type": "button", "label": "改用我已有的 Gitea 账号",
			"help": "连廊给你开了 Gitea 账号 " + f.Login + "；你在 Gitea 上另有账号的话，授权后改用它推送"})
	}
	return out
}

// renewForge replaces an OAuth token about to run out, and returns the
// credential this device holds then (nil for none).
func (c *Core) renewForge(ctx context.Context) *Forge {
	c.mu.Lock()
	f, device := c.st.Forge, c.st.DeviceID
	c.mu.Unlock()
	if f != nil && !f.current(device, time.Now()) {
		c.syncForge(ctx, false)
		c.mu.Lock()
		f = c.st.Forge
		c.mu.Unlock()
	}
	return f
}

// forgeGitEnv is the environment that has git send the member's Gitea
// token to the organisation's Gitea (only to remote URLs under its
// address), through GIT_CONFIG_* so it is not on the command line. An
// OAuth token about to run out is replaced first.
func (c *Core) forgeGitEnv(ctx context.Context, remote string) []string {
	f := c.renewForge(ctx)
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

package core

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/yiyiSmallti/precinct-dovetail/plugins/alcove/cloister/internal/cloister"
	"github.com/yiyiSmallti/precinct-dovetail/plugins/alcove/cloister/internal/orglink"
	alcove "github.com/yiyiSmallti/precinct-dovetail/sdk/alcove-plugin-go"
)

// joinFlow is one sign-in in progress: WeCom comes back to a loopback
// listener (or to alcove://plugin/@precinct/cloister/join) with a code.
type joinFlow struct {
	state    string
	redirect string
	url      string
	srv      *http.Server
	once     sync.Once
}

func (j *joinFlow) close() {
	j.once.Do(func() {
		if j.srv != nil {
			// Shutdown lets the callback finish writing its page.
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if j.srv.Shutdown(ctx) != nil {
				j.srv.Close()
			}
		}
	})
}

// JoinTimeout bounds how long a sign-in link stays usable.
const JoinTimeout = 10 * time.Minute

// startJoin opens a loopback listener and the sign-in page in the browser;
// the settings page shows the link too.
func (c *Core) startJoin(ctx context.Context) error {
	c.mu.Lock()
	server, joined, old := c.st.Server, c.inOrgLocked(), c.join
	c.mu.Unlock()
	if joined {
		return errors.New("已经加入组织；要换组织请先退出")
	}
	if server == "" {
		return errors.New("请先填写组织服务地址并保存")
	}
	if u, err := url.Parse(server); err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return fmt.Errorf("服务地址 %q 不是 http(s) 地址", server)
	}
	if old != nil {
		old.close()
	}
	b := make([]byte, 16)
	rand.Read(b)
	j := &joinFlow{state: hex.EncodeToString(b)}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	j.redirect = fmt.Sprintf("http://%s/cb", ln.Addr())
	mux := http.NewServeMux()
	mux.HandleFunc("/cb", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		err := c.finishJoin(r.Context(), q.Get("code"), q.Get("state"))
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprintf(w, "<!doctype html><meta charset=utf-8><p>加入组织失败：%s</p>", html.EscapeString(err.Error()))
			return
		}
		fmt.Fprint(w, "<!doctype html><meta charset=utf-8><p>已完成登录，可以回到 Alcove 了。</p>")
	})
	j.srv = &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go j.srv.Serve(ln)
	j.url = c.client().AuthorizeURL(j.redirect, j.state)
	c.mu.Lock()
	c.join = j
	c.mu.Unlock()
	time.AfterFunc(JoinTimeout, func() {
		c.mu.Lock()
		if c.join == j {
			c.join = nil
		}
		c.mu.Unlock()
		j.close()
	})
	c.refreshUI()
	c.openJoin()
	return nil
}

// openJoin opens the sign-in page of the join in progress.
func (c *Core) openJoin() {
	if u := c.JoinURL(); u != "" && c.cfg.OpenURL != nil {
		if err := c.cfg.OpenURL(u); err != nil {
			c.logf("warn", "opening the sign-in page: %v", err)
		}
	}
}

// JoinURL is the sign-in link of the join in progress, or "".
func (c *Core) JoinURL() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.join == nil {
		return ""
	}
	return c.join.url
}

// finishJoin trades the WeCom code for this device's registration.
func (c *Core) finishJoin(ctx context.Context, code, state string) error {
	c.mu.Lock()
	j := c.join
	name := c.st.DeviceName
	c.mu.Unlock()
	if j == nil || state == "" || state != j.state {
		return errors.New("登录链接已失效，请在 Alcove 里重新点「扫码加入组织」")
	}
	if code == "" {
		return errors.New("企业微信没有返回登录码")
	}
	g, err := c.client().Join(ctx, code, state, deviceInfo(name, c.cfg.Version))
	if err != nil {
		c.logf("warn", "joining with WeCom: %v", err)
		return errors.New(joinErrText(err))
	}
	c.mu.Lock()
	if c.join != j || c.inOrgLocked() {
		// Cancelled or replaced while the request ran.
		c.mu.Unlock()
		return errors.New("这次加入已取消")
	}
	c.join = nil
	err = c.adoptGrantLocked(g)
	c.mu.Unlock()
	go j.close() // after this answer is written
	return c.afterJoin(err)
}

// joinInvite joins with an invite code the organization's admin handed out
// (organizations without WeCom sign-in, Cloister API 1.8.0).
func (c *Core) joinInvite(ctx context.Context, code string) error {
	code = strings.TrimSpace(code)
	c.mu.Lock()
	server, name, joined := c.st.Server, c.st.DeviceName, c.inOrgLocked()
	c.mu.Unlock()
	switch {
	case joined:
		return errors.New("已经加入组织；要换组织请先退出")
	case server == "":
		return errors.New("请先填写组织服务地址")
	case code == "":
		return errors.New("请填写组织管理员给你的邀请码")
	}
	if u, err := url.Parse(server); err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return fmt.Errorf("服务地址 %q 不是 http(s) 地址", server)
	}
	g, err := c.client().JoinInvite(ctx, code, deviceInfo(name, c.cfg.Version))
	if err != nil {
		c.logf("warn", "joining with an invite code: %v", err)
		if cloister.Status(err) == http.StatusUnauthorized {
			return errors.New("邀请码不对，或者已经用过、被撤销、过期了。请找组织管理员要一个新的")
		}
		return errors.New(joinErrText(err))
	}
	c.mu.Lock()
	if c.inOrgLocked() {
		c.mu.Unlock()
		return errors.New("这台设备已经加入组织")
	}
	// A scan that was still open is no longer needed.
	j := c.join
	c.join = nil
	err = c.adoptGrantLocked(g)
	c.mu.Unlock()
	if j != nil {
		go j.close()
	}
	return c.afterJoin(err)
}

// joinErrText says why joining failed in plain words.
func joinErrText(err error) string {
	var e *cloister.Error
	if !errors.As(err, &e) || e.Status >= 500 {
		return orgErrText(err)
	}
	switch {
	case e.Status == http.StatusUnauthorized:
		return "企业微信登录没有通过，请回到 Alcove 重新点「加入组织」再扫一次码。"
	case e.Code == "forbidden":
		return "你加入组织的设备数已经到上限，请让组织管理员移除不用的设备后再试。"
	case e.Code == "conflict":
		return "你上次退出组织的清理还没做完，请过一分钟再试。"
	case e.Code == "invalid_request":
		return "登录信息不完整，请回到 Alcove 重新点「加入组织」。"
	}
	return "组织服务没有接受这次加入，请重新试一次；一直这样的话请联系组织管理员。"
}

// adoptGrantLocked takes a fresh registration as this device's membership.
// A device that was signed out keeps its org folders when it is the same
// member of the same organization again (takeOverLocked).
func (c *Core) adoptGrantLocked(g cloister.Grant) error {
	c.dropDirs = append(c.dropDirs, c.takeOverLocked(g)...)
	c.applyGrant(g)
	c.st.PolicyVersion, c.st.PolicyETag, c.st.LastEventID, c.st.InstanceID = 0, "", "", ""
	if err := c.save(); err != nil {
		c.grantUnsaved = true
		return err
	}
	return nil
}

func (c *Core) afterJoin(saveErr error) error {
	c.mu.Lock()
	drop := c.dropDirs
	c.dropDirs = nil
	c.mu.Unlock()
	c.removeDirsAfterSyncs(drop)
	if saveErr != nil {
		return saveErr
	}
	c.wake()
	c.refreshUI()
	c.publishProjectPage()
	return nil
}

func deviceInfo(name, version string) (d struct {
	Name          string `json:"name"`
	Platform      string `json:"platform"`
	ClientVersion string `json:"client_version,omitempty"`
}) {
	d.Name, d.Platform, d.ClientVersion = name, platform(), "cloister-plugin/"+version
	return
}

func (c *Core) cancelJoin() {
	c.mu.Lock()
	j := c.join
	c.join = nil
	c.mu.Unlock()
	if j != nil {
		j.close()
	}
	c.refreshUI()
}

// joinOffer is a join link that came in as a deep link: anyone can send
// such a link, so it only fills in the settings page and the user confirms
// it there. It is kept in memory only, like an invite code.
type joinOffer struct {
	server string
	invite string
}

// JoinLinkPrefix starts the link an organization's admin hands out to join
// in one step: alcove://plugin/@precinct/cloister/join?server=<address>,
// with &invite=<code> for organizations that join by invite code (without
// it, the link starts the WeCom sign-in).
const JoinLinkPrefix = "alcove://plugin/" + PluginName + "/join"

// parseJoinLink reads a join link's server address and invite code.
func parseJoinLink(raw string) (server, invite string, err error) {
	raw = strings.TrimSpace(raw)
	u, err := url.Parse(raw)
	if err != nil || !strings.HasPrefix(raw, JoinLinkPrefix) {
		return "", "", errors.New("这不是 Alcove 的组织加入链接，链接应以 " + JoinLinkPrefix + " 开头")
	}
	q := u.Query()
	server = strings.TrimRight(strings.TrimSpace(q.Get("server")), "/")
	if s, err := url.Parse(server); err != nil || (s.Scheme != "https" && s.Scheme != "http") || s.Host == "" {
		return "", "", errors.New("加入链接里没有有效的组织服务地址，请找组织管理员重新要一个")
	}
	return server, strings.TrimSpace(q.Get("invite")), nil
}

// offerJoin shows a join link on the settings page for the user to confirm.
func (c *Core) offerJoin(server, invite string) error {
	c.mu.Lock()
	switch {
	case c.inOrgLocked() && c.st.Server == server:
		c.mu.Unlock()
		return nil // already in this organization
	case c.inOrgLocked():
		c.mu.Unlock()
		return errors.New("已经加入了一个组织；要换组织请先在设置里退出")
	}
	c.offer = &joinOffer{server: server, invite: invite}
	c.mu.Unlock()
	c.refreshUI()
	return nil
}

// parseJoinInput parses what the user typed or pasted into the single join
// box: an alcove:// join link (even inside a pasted chat message), an
// http(s):// organization address (with optional ?invite=), or a bare
// domain name like cloister.example.com.
func parseJoinInput(raw string) (server, invite string, err error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", "", errors.New("请粘贴组织管理员发来的加入链接，或输入组织服务地址")
	}
	// 1. alcove:// join link, possibly embedded in a pasted message.
	if idx := strings.Index(raw, JoinLinkPrefix); idx >= 0 {
		token := raw[idx:]
		if end := strings.IndexAny(token, " \t\r\n\"'<>）)】」"); end >= 0 {
			token = token[:end]
		}
		return parseJoinLink(token)
	}
	// 2. http(s):// URL, possibly embedded in a pasted message.
	for _, scheme := range []string{"https://", "http://"} {
		if idx := strings.Index(raw, scheme); idx >= 0 {
			token := raw[idx:]
			if end := strings.IndexAny(token, " \t\r\n\"'<>）)】」"); end >= 0 {
				token = token[:end]
			}
			u, err := url.Parse(token)
			if err != nil || u.Host == "" {
				return "", "", fmt.Errorf("服务地址 %q 格式不正确", token)
			}
			inv := strings.TrimSpace(u.Query().Get("invite"))
			if inv != "" {
				return u.Scheme + "://" + u.Host, inv, nil
			}
			u.RawQuery, u.Fragment = "", ""
			return strings.TrimRight(u.String(), "/"), "", nil
		}
	}
	// 3. Bare invite code without a server address.
	if looksLikeInviteCode(raw) {
		return "", "", errors.New("这看起来是邀请码，请展开下方「使用邀请码或修改设备名」并填写组织服务地址，或向组织管理员要完整加入链接")
	}
	// 4. Bare domain (e.g. cloister.example.com or localhost:8080).
	if !strings.ContainsAny(raw, " \t\r\n") && (strings.Contains(raw, ".") || strings.HasPrefix(raw, "localhost")) {
		scheme := "https://"
		if strings.HasPrefix(raw, "localhost") || strings.HasPrefix(raw, "127.0.0.1") {
			scheme = "http://"
		}
		cand := strings.TrimRight(scheme+raw, "/")
		if u, err := url.Parse(cand); err == nil && u.Host != "" {
			return cand, "", nil
		}
	}
	return "", "", errors.New("未能识别加入链接或组织服务地址，请粘贴组织管理员发来的链接（alcove://... 或 https://...）")
}

func looksLikeInviteCode(s string) bool {
	parts := strings.Split(s, "-")
	if len(parts) < 3 {
		return false
	}
	for _, p := range parts {
		if len(p) < 3 || len(p) > 8 {
			return false
		}
		for _, r := range p {
			if !((r >= '0' && r <= '9') || (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z')) {
				return false
			}
		}
	}
	return true
}

// joinSmart joins from the single smart input box.
func (c *Core) joinSmart(ctx context.Context, raw string) error {
	server, invite, err := parseJoinInput(raw)
	if err != nil {
		return err
	}
	return c.joinWith(ctx, server, invite)
}

// joinLink joins with a link the user pasted on the settings page.
func (c *Core) joinLink(ctx context.Context, raw string) error {
	if strings.TrimSpace(raw) == "" {
		return errors.New("请粘贴组织管理员发给你的加入链接")
	}
	server, invite, err := parseJoinLink(raw)
	if err != nil {
		return err
	}
	return c.joinWith(ctx, server, invite)
}

// acceptOffer joins with the link the user confirmed.
func (c *Core) acceptOffer(ctx context.Context) error {
	c.mu.Lock()
	o := c.offer
	c.mu.Unlock()
	if o == nil {
		return errors.New("没有待确认的加入链接")
	}
	return c.joinWith(ctx, o.server, o.invite)
}

func (c *Core) dismissOffer() {
	c.mu.Lock()
	c.offer = nil
	c.mu.Unlock()
	c.refreshUI()
}

// joinWith takes server as the organization's address and joins it: with
// the invite code when there is one, else through the WeCom sign-in.
func (c *Core) joinWith(ctx context.Context, server, invite string) error {
	c.mu.Lock()
	if c.inOrgLocked() {
		c.mu.Unlock()
		return errors.New("已经加入组织；要换组织请先退出")
	}
	c.st.Server = server
	err := c.save()
	c.mu.Unlock()
	if err != nil {
		return err
	}
	if invite != "" {
		err = c.joinInvite(ctx, invite)
	} else {
		err = c.startJoin(ctx)
	}
	if err != nil {
		c.refreshUI() // the address shown has changed
		return err
	}
	c.mu.Lock()
	c.offer = nil
	c.mu.Unlock()
	c.refreshUI()
	return nil
}

func now() string { return time.Now().UTC().Format(time.RFC3339) }

// ---------- what Alcove calls ----------

// DeepLink handles alcove://plugin/@precinct/cloister/join?code=&state=
// (WeCom coming back through the alcove:// scheme), the admin's join link
// .../join?server=&invite= (see JoinLinkPrefix), and
// .../bot/activate?instance=&force=1 (the bot host's "switch back" link).
func (c *Core) DeepLink(ctx context.Context, raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return err
	}
	path := strings.TrimPrefix(u.Host+u.Path, "plugin/@precinct/cloister")
	q := u.Query()
	switch strings.Trim(path, "/") {
	case "join":
		if q.Has("server") && !q.Has("state") {
			server, invite, err := parseJoinLink(raw)
			if err != nil {
				return err
			}
			return c.offerJoin(server, invite)
		}
		return c.finishJoin(ctx, q.Get("code"), q.Get("state"))
	case "bot/activate":
		if q.Get("instance") == "" {
			return errors.New("activate link without instance")
		}
		return c.activate(ctx, q.Get("instance"), q.Get("force") == "1")
	}
	return fmt.Errorf("unknown cloister link %s", raw)
}

// UIAction handles the settings page, and the buttons of the cards the
// daily assistant shows for cloister (org.action).
func (c *Core) UIAction(ctx context.Context, contribution, action string, payload json.RawMessage) error {
	var p struct {
		Values map[string]any `json:"values"`
	}
	json.Unmarshal(payload, &p)
	switch contribution {
	case ProjectsID:
		return c.projectAction(ctx, action, p.Values)
	case SettingsID:
		if action == "env_save" || strings.HasPrefix(action, "env_remove:") {
			if err := c.changeEnvironment(action, p.Values); err != nil {
				return err
			}
			c.refreshUI()
			return nil
		}
		if action == "submit" || action == "join" || action == "join_invite" || action == "join_with_link" || action == "join_smart" || action == "join_offer" {
			if err := c.saveSettings(p.Values); err != nil {
				return err
			}
		}
		if op, id, ok := strings.Cut(action, ":"); ok {
			switch op {
			case "backup_local":
				dir, _ := p.Values["dir"].(string)
				org, _ := p.Values["org"].(string)
				return c.addBackup(ctx, id, dir, org)
			case "backup_now":
				return c.backupNow(ctx, id)
			case "sync":
				return c.syncNow(ctx, id)
			case "release":
				return c.yieldLease(ctx, id)
			case "take":
				return c.takeLease(ctx, id)
			case "mark_apply":
				// A danger button: the shell asked once more before sending
				// it. The choice is the row's select.
				choice, _ := p.Values["mark:"+id].(string)
				if choice == "" {
					return errors.New("先在上面选好这个文件夹的用途，再点「转为组织用途」")
				}
				if err := c.markWorkspace(ctx, id, choice); err != nil {
					return err
				}
				c.refreshLocalCards(ctx)
				return nil
			case "enroll":
				return c.enroll(ctx, id)
			case "repo":
				return nil // the code workspace row only shows where it is
			case "code_ws":
				// A clone's own button, after the shell asked once more:
				// code_ws:<workspace>:<owner/name>.
				at := strings.LastIndex(id, ":")
				if at < 0 {
					return fmt.Errorf("unknown action %s", action)
				}
				if err := c.markWorkspace(ctx, id[:at], "repo:"+id[at+1:]); err != nil {
					return err
				}
				c.refreshLocalCards(ctx)
				c.refreshUI()
				return nil
			case "dispatch":
				prompt, _ := p.Values["task:"+id].(string)
				tier, _ := p.Values["tier:"+id].(string)
				env, err := c.cloudSelection(tier, p.Values)
				if err != nil {
					return err
				}
				return c.dispatch(ctx, id, prompt, tier, env)
			}
		}
		switch action {
		case "submit":
			// A folder's mark:<id> choice is not applied here: it deletes
			// the folder at a wipe, so only its own danger button
			// (mark_apply) does it, after the shell asked once more.
			c.refreshLocalCards(ctx)
			return nil
		case "bot_primary":
			// The select's own action: a switch takes effect when it is
			// chosen, like the page's other switches, not with 保存.
			v, _ := p.Values["bot_primary"].(string)
			if v == "" || v == c.primary() {
				return nil
			}
			if err := c.activate(ctx, v, false); err != nil {
				// The page goes back to where the bot really runs.
				c.refreshUI()
				return err
			}
			c.mu.Lock()
			c.switched = v
			c.mu.Unlock()
			c.refreshUI()
			return nil
		case "join":
			return c.startJoin(ctx)
		case "join_invite":
			code, _ := p.Values["invite_code"].(string)
			return c.joinInvite(ctx, code)
		case "join_with_link":
			link, _ := p.Values["join_link"].(string)
			return c.joinLink(ctx, link)
		case "join_smart":
			raw, _ := p.Values["join_input"].(string)
			return c.joinSmart(ctx, raw)
		case "join_offer":
			return c.acceptOffer(ctx)
		case "join_offer_cancel":
			c.dismissOffer()
			return nil
		case "join_open":
			c.openJoin()
			return nil
		case "join_cancel":
			c.cancelJoin()
			return nil
		case "leave":
			return c.leave(ctx)
		case "peers_refresh":
			c.refreshPeers(ctx)
			return nil
		case "forge_bind":
			return c.startForgeBinding(ctx)
		case "forge_bind_open":
			c.openForgeBinding()
			return nil
		case "forge_create":
			return c.requestForgeAccount(ctx)
		}
		return fmt.Errorf("unknown action %s/%s", contribution, action)
	}
	if id, ok := strings.CutPrefix(contribution, taskCardPrefix); ok {
		return c.taskAction(ctx, id, action)
	}
	if id, ok := strings.CutPrefix(contribution, localCardPrefix); ok {
		return c.localTaskAction(ctx, id, action)
	}
	c.mu.Lock()
	card, ok := c.st.Cards[contribution]
	c.mu.Unlock()
	if !ok {
		return fmt.Errorf("unknown action %s/%s", contribution, action)
	}
	for _, a := range card.Actions {
		if a.ID != action {
			continue
		}
		if a.Kind == "deeplink" {
			return c.DeepLink(ctx, a.URL)
		}
		return c.call(ctx, func(tok string) error { return c.client().Action(ctx, tok, a.ID, card.MessageID, a.Kind) })
	}
	return fmt.Errorf("unknown action %s/%s", contribution, action)
}

func (c *Core) saveSettings(v map[string]any) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if s, ok := v["server_url"].(string); ok {
		s = strings.TrimRight(strings.TrimSpace(s), "/")
		if s != c.st.Server {
			if c.inOrgLocked() {
				return errors.New("已加入组织时不能更换服务地址；请先退出组织")
			}
			c.st.Server = s
		}
	}
	if s, ok := v["device_name"].(string); ok && strings.TrimSpace(s) != "" {
		c.st.DeviceName = strings.TrimSpace(s)
	}
	return c.save()
}

// primary is "device" when this device is the bot's active instance,
// "cloud" when the cloud is, else "".
func (c *Core) primary() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, in := range c.instances {
		if in.State == "active" {
			if in.InstanceID == c.st.InstanceID {
				return "device"
			}
			if in.Kind == "cloud" {
				return "cloud"
			}
			return "other"
		}
	}
	return ""
}

// showMessage hands a bot message (outbox.message) to the daily assistant.
func (c *Core) showMessage(ctx context.Context, raw json.RawMessage) error {
	var m struct {
		ID      string `json:"id"`
		Text    string `json:"text"`
		At      string `json:"at"`
		Channel struct {
			Source string `json:"source"`
			Thread string `json:"thread"`
		} `json:"channel"`
		Kind string `json:"kind"` // acknowledgement | reply | notice
		// A message about a project Issue (the cloud runner's
		// 「方案暂未就绪」) names it; older servers send none.
		Meta struct {
			IssueID string `json:"issue_id"`
			Repo    string `json:"repo"`
		} `json:"meta"`
		Actions []messageAction `json:"actions"`
	}
	if err := json.Unmarshal(raw, &m); err != nil || m.ID == "" {
		return nil
	}
	// Without a meta the thread tells the Issue: the bot's replies in it,
	// the server's 请评审 and 需要修改. Alcove then notifies the person of a
	// step once, however many of these come at it.
	var issue *orglink.Issue
	id := m.Meta.IssueID
	if id == "" {
		id, _ = strings.CutPrefix(m.Channel.Thread, "issue:")
		if id == m.Channel.Thread {
			id = ""
		}
	}
	if id != "" || m.Meta.Repo != "" {
		issue = &orglink.Issue{ID: id, Repo: m.Meta.Repo}
		if m.Kind == "acknowledgement" {
			issue.Step = alcove.IssueAccepted
		}
	}
	item := alcove.InboxItem{ID: "msg-" + m.ID, Kind: "message", Text: m.Text, TS: m.At}
	if len(m.Actions) > 0 {
		card := &alcove.Card{Body: m.Text, Actions: []alcove.CardAction{}}
		for _, a := range m.Actions {
			style := ""
			switch a.Kind {
			case "confirm":
				style = "primary"
			case "reject":
				style = "danger"
			}
			card.Actions = append(card.Actions, alcove.CardAction{ID: a.ID, Label: a.Label, Style: style})
		}
		item.Kind, item.Text, item.Card = "card", "", card
		c.mu.Lock()
		if c.st.Cards == nil {
			c.st.Cards = map[string]Card{}
		}
		c.st.Cards[item.ID] = Card{MessageID: m.ID, Actions: m.Actions, At: time.Now().UTC()}
		pruneCards(c.st.Cards, 200)
		c.save()
		c.mu.Unlock()
	}
	return c.postAbout(item, issue)
}

func pruneCards(m map[string]Card, keep int) {
	for len(m) > keep {
		oldest := ""
		for id, cd := range m {
			if oldest == "" || cd.At.Before(m[oldest].At) {
				oldest = id
			}
		}
		delete(m, oldest)
	}
}

// ---------- settings page ----------

// Status is a one-line summary of the membership for the settings page.
func (c *Core) Status() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.statusLocked()
}

func (c *Core) statusLocked() string {
	st := c.st
	switch {
	case st.DeviceState == "" && c.join != nil:
		return fmt.Sprintf("等待扫码登录：登录页已在浏览器打开，%d 分钟内有效。没有打开的话，把这个地址复制到浏览器：%s",
			int(JoinTimeout/time.Minute), c.join.url)
	case st.DeviceState == "" && c.offer != nil:
		how := "加入时会打开企业微信扫码登录页"
		if c.offer.invite != "" {
			how = "链接里带了邀请码"
		}
		return fmt.Sprintf("收到一个加入组织的链接，组织服务地址是 %s（%s）。确认这是你们组织的地址后，点「加入这个组织」；加入后还要等组织管理员批准这台设备。", c.offer.server, how)
	case st.DeviceState == "":
		return "未加入组织。粘贴组织管理员发来的加入链接，或输入组织服务地址。在聊天里直接点开加入链接也会打开这里。"
	case st.DeviceState == stateSignedOut:
		return signedOutText + c.graceLineLocked(time.Now())
	case st.DeviceState == "pending":
		return fmt.Sprintf("本设备「%s」已提交加入申请，等待组织管理员批准这台设备。", st.DeviceName) + c.graceLineLocked(time.Now())
	}
	var who []string
	if st.DisplayName != "" {
		who = append(who, st.DisplayName)
	}
	if st.Department != "" && strings.Trim(st.Department, "0123456789") != "" {
		// A bare number is a department id, not a name.
		who = append(who, st.Department)
	}
	s := "已加入组织"
	if len(who) > 0 {
		s += "（" + strings.Join(who, "，") + "）"
	}
	s += fmt.Sprintf("，本设备「%s」已获组织管理员批准", st.DeviceName)
	switch {
	case c.streaming:
		s += "，已连接。"
	case c.lastErr != "":
		s += "。" + c.lastErr
	default:
		s += "，连接中…"
	}
	if c.claimErr != "" {
		s += c.claimErr
	}
	s += c.forgeTextLocked(time.Now())
	return s + c.graceLineLocked(time.Now())
}

// graceLineLocked says when the workspace key's offline grace runs out and
// checkKeyExpiry deletes the org folders here, louder in the last day; ""
// when there is nothing it would delete. The caller holds mu.
func (c *Core) graceLineLocked(now time.Time) string {
	st := c.st
	k := st.WorkspaceKey
	if k == nil || len(st.Workspaces)+len(st.Backups) == 0 || len(st.Workspaces)+len(st.RepoWorkspaces)+len(st.FileWorkspaces) == 0 {
		return ""
	}
	t, err := time.Parse(time.RFC3339, k.NotAfter)
	if err != nil {
		return ""
	}
	t = t.Local()
	when := t.Format("1月2日 15:04")
	if t.Year() != now.Year() {
		when = t.Format("2006年1月2日 15:04")
	}
	switch left := t.Sub(now); {
	case left <= 0:
		return "【注意】离线已超过组织允许的期限，本机的组织文件夹马上会被删除；没同步的修改会丢失。"
	case left < 24*time.Hour:
		return fmt.Sprintf("【注意】离线超过 %s（不到 1 天后）将删除本机的组织文件夹，请尽快联网。", when)
	}
	return fmt.Sprintf("离线超过 %s 将删除本机的组织文件夹，请在此之前联网。", when)
}

// doomedLocked lists the folders a wipe deletes from this device, as the
// leave button names them; the caller holds mu.
func (c *Core) doomedLocked() string {
	var names []string
	add := func(name, dir string) {
		if name == "" {
			name = filepath.Base(dir)
		}
		names = append(names, fmt.Sprintf("「%s」（%s）", name, dir))
	}
	for _, w := range c.st.Workspaces {
		add(w.Name, w.Dir)
	}
	for _, w := range c.st.RepoWorkspaces {
		add(w.Name, w.Dir)
	}
	for _, w := range c.st.FileWorkspaces {
		add(w.Name, w.Dir)
	}
	if len(names) == 0 {
		return "本机现在没有组织文件夹。"
	}
	sort.Strings(names)
	return "本机将删除：" + strings.Join(names, "、") + "。"
}

// Page is the settings_page contribution as things stand.
func (c *Core) Page() map[string]any {
	c.mu.Lock()
	defer c.mu.Unlock()
	st := c.st
	serverField := map[string]any{"id": "server_url", "type": "text", "label": "组织服务地址", "placeholder": "https://cloister.example.com", "value": st.Server}
	deviceField := map[string]any{"id": "device_name", "type": "text", "label": "本设备名称", "value": st.DeviceName, "help": "组织管理员审批时看到的名字"}
	pageTitle := "组织"
	submit := true
	var sections []map[string]any
	switch {
	case st.DeviceState == "" && c.join != nil:
		pageTitle, submit = "等待扫码登录", false
		sections = append(sections, map[string]any{
			"title":       "等待扫码登录",
			"description": c.statusLocked(),
			"fields": []map[string]any{
				{"id": "join_open", "type": "button", "label": "重新打开登录页", "style": "primary"},
				{"id": "join_cancel", "type": "button", "label": "取消加入"},
			},
		})
	case st.DeviceState == "" && c.offer != nil:
		pageTitle, submit = "确认加入组织", false
		sections = append(sections, map[string]any{
			"title":       "确认加入组织",
			"description": c.statusLocked(),
			"fields": []map[string]any{
				deviceField,
				{"id": "join_offer", "type": "button", "label": "加入这个组织", "style": "primary"},
				{"id": "join_offer_cancel", "type": "button", "label": "不加入"},
			},
		})
	case st.DeviceState == "":
		pageTitle, submit = "加入组织", false
		sections = append(sections, map[string]any{
			"title":       "加入组织",
			"description": c.statusLocked(),
			"fields": []map[string]any{
				{"id": "join_input", "type": "text", "label": "加入链接或组织地址",
					"placeholder": "alcove://... 或 https://cloister.example.com",
					"help":        "支持粘贴加入链接、组织域名或整段邀请消息"},
				{"id": "join_smart", "type": "button", "label": "加入组织", "style": "primary"},
			},
		})
		moreTitle := "使用邀请码或修改设备名"
		if st.DeviceName != "" {
			moreTitle = fmt.Sprintf("使用邀请码或修改设备名（当前：%s）", st.DeviceName)
		}
		sections = append(sections, map[string]any{
			"title":       moreTitle,
			"collapsible": true,
			"fields": []map[string]any{
				deviceField,
				serverField,
				{"id": "invite_code", "type": "text", "label": "邀请码", "placeholder": "XXXX-XXXX-XXXX-XXXX-XXXX",
					"help": "组织没开企业微信扫码登录时，由组织管理员发给你；只能用一次"},
				{"id": "join_invite", "type": "button", "label": "用邀请码加入"},
			},
		})
	case st.DeviceState == stateSignedOut:
		pageTitle, submit = "重新加入组织", false
		sections = append(sections, map[string]any{
			"title":       "重新加入组织",
			"description": c.statusLocked(),
			"fields": []map[string]any{
				{"id": "join_input", "type": "text", "label": "加入链接或组织地址", "value": st.Server,
					"help": "重新加入同一个组织后，本机的组织文件夹会接着用"},
				{"id": "join_smart", "type": "button", "label": "重新加入", "style": "primary"},
				{"id": "leave", "type": "button", "label": "退出组织", "style": "danger",
					"help": "只清除本机的组织数据，并删除本机的组织文件夹；没同步的修改会丢失。你的其他设备不受影响。" + c.doomedLocked()},
			},
		})
	case st.DeviceState == "pending":
		submit = false
		sections = append(sections, map[string]any{
			"title":       "组织",
			"description": c.statusLocked(),
			"fields": []map[string]any{
				{"id": "leave", "type": "button", "label": "退出组织", "style": "danger",
					"help": "清除本机的申请记录（组织管理员那边仍会看到这条申请）"},
			},
		})
	default:
		fields := append([]map[string]any{serverField, deviceField}, c.forgeFieldsLocked(time.Now())...)
		sections = append(sections, map[string]any{
			"title":       "组织",
			"description": c.statusLocked(),
			"fields": append(fields, map[string]any{"id": "leave", "type": "button", "label": "退出组织", "style": "danger",
				"help": "你所有设备都会退出组织，并删除各设备上的组织文件夹；没同步的修改会丢失。" + c.doomedLocked()}),
		})
	}
	if st.DeviceState == "approved" && len(c.instances) > 0 {
		value := ""
		desc := []string{}
		for _, in := range c.instances {
			name := in.DisplayName
			if in.Kind == "cloud" {
				name = "云端"
			} else if name == "" {
				name = in.DeviceID
			}
			if in.InstanceID == st.InstanceID {
				name += "（本机）"
			}
			desc = append(desc, fmt.Sprintf("%s：%s", name, map[string]string{"active": "主力", "standby": "待命", "unreachable": "离线"}[in.State]))
			if in.State == "active" {
				switch {
				case in.InstanceID == st.InstanceID:
					value = "device"
				case in.Kind == "cloud":
					value = "cloud"
				}
			}
		}
		about := "组织里的日常助手同一时间只在一处运行。" + strings.Join(desc, "；") + "。"
		if c.switched != "" && c.switched == value {
			about += "已切换并保存：主力环境现在是" + map[string]string{"cloud": "云端", "device": "本机"}[value] + "。"
		}
		if nt := st.BotNotTaken; nt != nil && len(nt.Tables) > 0 {
			about += notTakenText(nt)
		}
		sections = append(sections, map[string]any{
			"title":       "日常助手",
			"description": about,
			"fields": []map[string]any{{"id": "bot_primary", "type": "select", "label": "主力环境", "value": value, "action": "bot_primary",
				"help":    "选中即切换，不用点「保存」",
				"options": []map[string]string{{"value": "cloud", "label": "云端"}, {"value": "device", "label": "本机"}}}},
		})
	}
	if st.DeviceState == "approved" && c.meshHost() != nil {
		sections = append(sections, c.peersSection())
	}
	if st.DeviceState == "approved" {
		sections = append(sections, c.environmentSection(), c.workspaceSection())
	}
	out := map[string]any{"id": SettingsID, "type": "settings_page", "title": pageTitle, "sections": sections}
	if st.DeviceState == "approved" {
		out["localBackupOrg"] = st.OrgID
	}
	if !submit {
		out["submit"] = false
	}
	return out
}

// refreshUI re-sends the settings page (errors are only logged).
// Refreshes come from several goroutines (the run loop, the stream, a click).
// Each builds the page and then sends it; uiMu spans both, so that a page
// built earlier never reaches the host after one built later and leaves the
// settings page showing the older state.
func (c *Core) refreshUI() {
	c.uiMu.Lock()
	defer c.uiMu.Unlock()
	c.readRemotes()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := c.h.UIUpdate(ctx, SettingsID, c.Page()); err != nil {
		c.logf("debug", "settings page update: %v", err)
	}
}

// workspaceSection is the settings page's org workspaces; the caller holds
// mu.
func (c *Core) workspaceSection() map[string]any {
	var fields []map[string]any
	ids := make([]string, 0, len(c.known)+len(c.st.Workspaces))
	seen := map[string]bool{}
	for id := range c.st.Workspaces {
		ids, seen[id] = append(ids, id), true
	}
	for id := range c.known {
		if !seen[id] {
			ids = append(ids, id)
		}
	}
	name := func(id string) string {
		if w := c.st.Workspaces[id]; w != nil {
			return w.Name
		}
		return c.known[id].Name
	}
	sort.Slice(ids, func(i, j int) bool { return name(ids[i]) < name(ids[j]) })
	linked := map[string]bool{}
	for _, w := range c.st.Workspaces {
		linked[w.CloudID] = true
	}
	for _, w := range c.st.Backups {
		linked[w.CloudID] = true
	}
	wanted, cloned := c.wantedReposLocked(), map[string]bool{}
	for _, id := range ids {
		if b := c.st.Backups[id]; b != nil {
			help := fmt.Sprintf("组织备份文件夹 · 只上传备份 · 版本 %d · %s。退出组织后保留本地文件。", b.Revision, b.Dir)
			if b.Err != "" {
				help += " " + b.Err
			}
			fields = append(fields, map[string]any{"id": "backup_now:" + id, "type": "button", "label": "立即备份「" + b.Name + "」", "help": help})
			continue
		}
		if r := c.st.RepoWorkspaces[id]; r != nil {
			fields = append(fields, map[string]any{"id": "repo:" + id, "type": "button", "label": "代码工作区「" + r.Name + "」",
				"help": "仓库 " + r.Repo + " · " + r.Dir + " · 本机执行这个仓库的代码类 Issue，分支用你本机的 git 凭据推送；不同步到组织"})
			continue
		}
		if f := c.st.FileWorkspaces[id]; f != nil {
			fields = append(fields, map[string]any{"id": "files:" + id, "type": "button", "label": "文件工作区「" + f.Name + "」",
				"help": "项目 " + f.Project + " · " + f.Dir + " · 本机执行这个项目的文件类 Issue：开工时换成项目工作区当前版本的副本，结果作为交付提交，不改项目工作区"})
			continue
		}
		if w := c.st.Workspaces[id]; w != nil {
			state := "本机持有写入权"
			switch {
			case w.Removed && w.holding():
				state = "已从 Alcove 移除，同步后交出写入权；文件夹仍按组织数据管理"
			case w.Removed:
				state = "已从 Alcove 移除，本机不再持有写入权；文件夹仍按组织数据管理"
			case c.restarting[id] > 0:
				// Not "writable" yet: a message sent now would reach the
				// runtime that is being stopped.
				state = "写入权变了，正在重启本机运行时"
			case w.holding():
			case w.Yielded && w.Holder.Kind != "":
				state = "本机已交出写入权，现在由" + c.holderNameLocked(w.Holder) + "持有，本机只读"
			case w.Yielded:
				state = "本机已交出写入权，只读；要在这台设备上改，点「取回写入权」"
			case w.Holder.Kind != "":
				state = c.holderNameLocked(w.Holder) + "持有写入权，本机只读"
			default:
				state = "本机只读（等待取得写入权）"
			}
			help := fmt.Sprintf("组织工作区 · %s · 版本 %d · %s", dataClasses[w.DataClass], w.Revision, state)
			if w.Err != "" {
				help += "。" + w.Err
			}
			fields = append(fields, map[string]any{"id": "sync:" + id, "type": "button", "label": "同步「" + w.Name + "」", "help": help})
			switch {
			case w.holding() && !w.Removed:
				fields = append(fields, map[string]any{"id": "release:" + id, "type": "button", "label": "交出写入权",
					"help": "先同步本机的修改，再把写入权交出去，让你的其他设备或云端可以写；交出后本机只读"})
			case w.Yielded && !w.Removed:
				fields = append(fields, map[string]any{"id": "take:" + id, "type": "button", "label": "取回写入权",
					"help": "写入权空着时，本机取回来并拉取最新版本"})
			}
			if w.holding() && !w.Removed {
				fields = append(fields,
					map[string]any{"id": "task:" + id, "type": "text", "label": "派到云端：要完成的任务", "placeholder": "例如：把 data/ 下的报表汇总成季度报告"},
					c.environmentField(id),
					map[string]any{"id": "dispatch:" + id, "type": "button", "label": "派到云端", "style": "primary", "help": "先同步，再把写入权交给云端任务；任务暂停或结束后结果自动拉回本机"})
			}
			continue
		}
		// A clone of a repository a code Issue waits for gets one button
		// that does it; the shell asks once more, because the folder (the
		// member's clone, with its local branches) becomes org data.
		dir := c.known[id].Dir
		for _, repo := range wanted {
			if !remotesInclude(c.remotes[dir], repo) {
				continue
			}
			cloned[repo] = true
			fields = append(fields, map[string]any{"id": "code_ws:" + id + ":" + repo, "type": "button", "label": "设为 " + repo + " 的代码工作区", "style": "danger",
				"help": "「" + c.known[id].Name + "」（" + dir + "）是 " + repo + " 的 clone。设好后，这个仓库派给你的代码类 Issue 在这里本机执行，模型走组织网关，会话上传到连廊，分支用你的 Gitea 凭据推送；" +
					"不能改回个人。退出组织、设备被撤销或离线超过组织允许的天数时，会删除这个文件夹，没推送的分支和提交一起删除。"})
		}
		opts := []map[string]string{{"value": "", "label": "个人工作区"}}
		for _, k := range []string{"internal", "confidential", "public"} {
			opts = append(opts, map[string]string{"value": "new:" + k, "label": "设为组织工作区（" + dataClasses[k] + "）"})
		}
		for project := range c.st.WantedFiles {
			if c.fileWorkspaceLocked(project) == nil {
				opts = append(opts, map[string]string{"value": "files:" + project, "label": "设为项目 " + project + " 的文件工作区（要是空文件夹，不是 git 仓库）"})
			}
		}
		for _, cw := range c.cloudWS {
			if !linked[cw.WorkspaceID] {
				opts = append(opts, map[string]string{"value": "link:" + cw.WorkspaceID, "label": "关联组织工作区「" + cw.Name + "」（拉到这个文件夹）"})
			}
		}
		fields = append(fields,
			map[string]any{"id": "mark:" + id, "type": "select", "label": c.known[id].Name, "value": "", "options": opts,
				"help": c.known[id].Dir + " · 选好用途后点下面的「转为组织用途」"},
			map[string]any{"id": "mark_apply:" + id, "type": "button", "label": "转为组织用途", "style": "danger",
				"help": "按上面选的用途转换「" + c.known[id].Name + "」。转换后不能改回个人；退出组织或被移出时，会删除这个文件夹本身（" + c.known[id].Dir + "）"})
	}
	description := "组织备份文件夹只上传备份，退出组织后保留原文件夹。下面的删除规则只适用于组织工作区：组织工作区的模型调用走组织网关，内容同步到组织云端，可以派到云端运行。设为组织工作区后不能改回个人；" +
		"退出组织、设备被撤销或离线超过组织允许的天数时，这个文件夹会从本机整个删除。"
	for _, repo := range wanted {
		if !cloned[repo] {
			description += "\n仓库 " + repo + " 有代码类 Issue 等着在本机做，但 Alcove 的工作区里还没有它的 clone：把它 clone 到一个文件夹、在 Alcove 里添加为工作区，这里就会出现「设为 " + repo + " 的代码工作区」。"
		}
	}
	return map[string]any{
		"title":       "组织工作区",
		"description": description,
		"fields":      fields,
	}
}

// tableNames are the org bot's tables as the settings page names them.
var tableNames = map[string]string{
	"schedule": "日程", "todo": "待办", "memory": "记忆", "outbox": "待发消息", "effect": "待办动作",
	"trigger": "收到的消息", "trigger_thread": "对话", "thread": "对话", "disposition": "处理结果",
	"ticket": "任务", "decision": "决定", "kv": "设置",
}

// notTakenText says what of the org bot's changes made here the cloud did
// not take, and that this device's copy follows the cloud's.
func notTakenText(nt *NotTaken) string {
	byName := map[string]int{}
	total := 0
	for t, n := range nt.Tables {
		name := tableNames[t]
		if name == "" {
			name = t
		}
		byName[name] += n
		total += n
	}
	names := make([]string, 0, len(byName))
	for name := range byName {
		names = append(names, name)
	}
	sort.Strings(names)
	parts := make([]string, 0, len(names))
	for _, name := range names {
		parts = append(parts, fmt.Sprintf("%s %d", name, byName[name]))
	}
	return fmt.Sprintf("%s：本机离线期间日常助手被切到了别处，本机这期间的 %d 处改动没有采用（%s），本机已改回云端的版本。",
		nt.At.Local().Format("1月2日 15:04"), total, strings.Join(parts, "、"))
}

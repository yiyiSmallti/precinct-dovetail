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
	"strings"
	"sync"
	"time"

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

// startJoin opens a loopback listener and posts the sign-in link.
func (c *Core) startJoin(ctx context.Context) error {
	c.mu.Lock()
	server, joined, old := c.st.Server, c.st.DeviceState != "", c.join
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
	return c.h.InboxPost(ctx, alcove.InboxItem{ID: JoinItemID, Kind: "card", TS: now(), Card: &alcove.Card{
		Title: "加入组织",
		Body: fmt.Sprintf("用企业微信扫码登录：[打开登录页](%s)\n\n链接 %d 分钟内有效。登录后本设备会登记到组织，管理员批准后即可使用组织功能。",
			j.url, int(JoinTimeout/time.Minute)),
		Actions: []alcove.CardAction{{ID: "cancel", Label: "取消"}},
	}})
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
		return err
	}
	c.mu.Lock()
	if c.join != j || c.st.DeviceState != "" {
		// Cancelled or replaced while the request ran.
		c.mu.Unlock()
		return errors.New("这次加入已取消")
	}
	c.join = nil
	c.applyGrant(g)
	c.st.PolicyVersion, c.st.LastEventID, c.st.InstanceID = 0, "", ""
	err = c.save()
	c.mu.Unlock()
	go j.close() // after this answer is written
	if err != nil {
		return err
	}
	text := fmt.Sprintf("已加入组织 %s，本设备「%s」正在等待管理员批准。", g.OrgID, name)
	if g.DeviceState == "approved" {
		text = fmt.Sprintf("已加入组织 %s，本设备「%s」已批准。", g.OrgID, name)
	}
	c.h.InboxPost(ctx, alcove.InboxItem{ID: JoinItemID, Kind: "message", Text: text, TS: now()})
	c.wake()
	c.refreshUI()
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
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		c.h.InboxPost(ctx, alcove.InboxItem{ID: JoinItemID, Kind: "message", Text: "已取消加入组织。", TS: now()})
	}
	c.refreshUI()
}

func now() string { return time.Now().UTC().Format(time.RFC3339) }

// ---------- what Alcove calls ----------

// DeepLink handles alcove://plugin/@precinct/cloister/join?code=&state=
// (WeCom coming back through the alcove:// scheme) and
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
		return c.finishJoin(ctx, q.Get("code"), q.Get("state"))
	case "bot/activate":
		if q.Get("instance") == "" {
			return errors.New("activate link without instance")
		}
		return c.activate(ctx, q.Get("instance"), q.Get("force") == "1")
	}
	return fmt.Errorf("unknown cloister link %s", raw)
}

// InboxInput sends what the user typed in the cloister view to the bot.
func (c *Core) InboxInput(ctx context.Context, id, text string) error {
	if strings.TrimSpace(text) == "" {
		return nil
	}
	err := c.call(ctx, func(tok string) error { return c.client().Message(ctx, tok, id, text) })
	switch {
	case errors.Is(err, errNotJoined):
		return errors.New("还没有加入组织：在设置页点「扫码加入组织」")
	case errors.Is(err, errPending):
		return errors.New("本设备还在等管理员批准")
	}
	return err
}

// UIAction handles the settings page and card buttons.
func (c *Core) UIAction(ctx context.Context, contribution, action string, payload json.RawMessage) error {
	var p struct {
		Values map[string]any `json:"values"`
	}
	json.Unmarshal(payload, &p)
	switch contribution {
	case SettingsID:
		if action == "submit" || action == "join" {
			if err := c.saveSettings(p.Values); err != nil {
				return err
			}
		}
		switch action {
		case "submit":
			if v, ok := p.Values["bot_primary"].(string); ok && v != "" && v != c.primary() {
				return c.activate(ctx, v, false)
			}
			return nil
		case "join":
			return c.startJoin(ctx)
		case "leave":
			return c.leave(ctx)
		}
	case JoinItemID:
		if action == "cancel" {
			c.cancelJoin()
		}
		return nil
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
			if c.st.DeviceState != "" {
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

// showMessage puts a bot message (outbox.message) in the cloister view.
func (c *Core) showMessage(ctx context.Context, raw json.RawMessage) error {
	var m struct {
		ID      string          `json:"id"`
		Text    string          `json:"text"`
		At      string          `json:"at"`
		Actions []messageAction `json:"actions"`
	}
	if err := json.Unmarshal(raw, &m); err != nil || m.ID == "" {
		return nil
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
	return c.h.InboxPost(ctx, item)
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
		return "等待扫码登录（链接在对话里）。"
	case st.DeviceState == "":
		return "未加入组织。填好服务地址后点「扫码加入组织」。"
	case st.DeviceState == "pending":
		return fmt.Sprintf("已登记到组织 %s，本设备「%s」等待管理员批准。", st.OrgID, st.DeviceName)
	}
	who := st.OrgUserID
	if st.DisplayName != "" {
		who = st.DisplayName
	}
	if st.Department != "" {
		who += "，" + st.Department
	}
	s := fmt.Sprintf("已加入组织 %s（%s），本设备「%s」已批准", st.OrgID, who, st.DeviceName)
	if st.PolicyVersion > 0 {
		s += fmt.Sprintf("，策略 v%d", st.PolicyVersion)
	}
	switch {
	case c.streaming:
		s += "，已连接。"
	case c.lastErr != "":
		s += "。" + c.lastErr
	default:
		s += "，连接中…"
	}
	return s
}

// Page is the settings_page contribution as things stand.
func (c *Core) Page() map[string]any {
	c.mu.Lock()
	defer c.mu.Unlock()
	st := c.st
	org := []map[string]any{
		{"id": "server_url", "type": "text", "label": "组织服务地址", "placeholder": "https://cloister.example.com", "value": st.Server},
		{"id": "device_name", "type": "text", "label": "本设备名称", "value": st.DeviceName, "help": "管理员审批时看到的名字"},
	}
	if st.DeviceState == "" {
		org = append(org, map[string]any{"id": "join", "type": "button", "label": "扫码加入组织", "style": "primary"})
	} else {
		org = append(org, map[string]any{"id": "leave", "type": "button", "label": "退出组织", "style": "danger",
			"help": "撤销本设备并清除本机的组织数据"})
	}
	sections := []map[string]any{{"title": "组织", "description": c.statusLocked(), "fields": org}}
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
		sections = append(sections, map[string]any{
			"title":       "日常助手",
			"description": "组织里的日常助手同一时间只在一处运行。" + strings.Join(desc, "；") + "。",
			"fields": []map[string]any{{"id": "bot_primary", "type": "select", "label": "主力环境", "value": value,
				"options": []map[string]string{{"value": "cloud", "label": "云端"}, {"value": "device", "label": "本机"}}}},
		})
	}
	return map[string]any{"id": SettingsID, "type": "settings_page", "title": "组织", "sections": sections}
}

// refreshUI re-sends the settings page (errors are only logged).
func (c *Core) refreshUI() {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := c.h.UIUpdate(ctx, SettingsID, c.Page()); err != nil {
		c.logf("debug", "settings page update: %v", err)
	}
}

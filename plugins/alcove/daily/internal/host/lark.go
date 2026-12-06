package host

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"math/big"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/yiyiSmallti/precinct-dovetail/sdk/alcove-plugin-go/jsonrpc"
)

// The Feishu channel: the person talks to the bot from Feishu through their
// own Feishu bot, which lark-cli is signed in as. The host consumes the
// bot's message events (lark-cli event consume, as the engine's Feishu
// Source does), and takes direct messages from one person only: whoever
// sent the pairing code shown on the 消息通道 page. Their messages become
// Triggers of the host source "lark"; replies go back with lark-cli as
// replies to the message they answer. The plugin never sees the bot's
// credentials, which stay in lark-cli's own configuration, and lark-cli must
// be in strict bot mode so that nothing here can act as a person.

// LarkState is the channel's setting and binding.
type LarkState struct {
	On     bool   `json:"on,omitempty"`
	CLI    string `json:"cli,omitempty"`    // lark-cli path; empty: looked up
	Mirror bool   `json:"mirror,omitempty"` // reminders also go to Feishu
	Owner  string `json:"owner,omitempty"`  // the bound person's open_id
	Chat   string `json:"chat,omitempty"`   // their direct chat with the bot
	Code   string `json:"code,omitempty"`   // pairing code while unbound
	// Seen are message ids taken, against the event stream repeating them.
	Seen map[string]time.Time `json:"seen,omitempty"`
}

// LarkView is what the page shows of the channel.
type LarkView struct {
	LarkState
	Status string // what the consumer is doing, in words
	Error  bool
}

// larkSource is the host source of Feishu messages (HOST_SOURCES "lark").
const larkSource = "lark"

// larkEvent is a message as lark-cli event consume prints it.
type larkEvent struct {
	MessageID  string `json:"message_id"`
	ChatID     string `json:"chat_id"`
	ChatType   string `json:"chat_type"`
	SenderID   string `json:"sender_id"`
	SenderType string `json:"sender_type"`
	Content    string `json:"content"`
	CreateTime string `json:"create_time"`
}

// Lark returns the channel for the page.
func (h *Host) Lark() LarkView {
	h.mu.Lock()
	defer h.mu.Unlock()
	v := LarkView{LarkState: h.st.Lark, Status: h.larkStatus, Error: h.larkErr}
	v.Seen = nil
	return v
}

// SetLark turns the channel on or off and sets the lark-cli path and the
// reminder mirror. Turning it on while unbound makes a pairing code.
func (h *Host) SetLark(on bool, cli string, mirror bool) error {
	cli = strings.TrimSpace(cli)
	if cli != "" && !filepath.IsAbs(cli) {
		return fmt.Errorf("lark-cli 路径要写完整路径，或者留空让我自己找")
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	prev := h.st.Lark
	h.st.Lark.On, h.st.Lark.CLI, h.st.Lark.Mirror = on, cli, mirror
	if on && h.st.Lark.Owner == "" && h.st.Lark.Code == "" {
		h.st.Lark.Code = pairingCode()
	}
	if err := h.saveLocked(); err != nil {
		h.st.Lark = prev
		return err
	}
	h.larkRestartLocked()
	h.changedLocked()
	return nil
}

// UnbindLark forgets the bound person; a new pairing code is made.
func (h *Host) UnbindLark() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	prev := h.st.Lark
	h.st.Lark.Owner, h.st.Lark.Chat, h.st.Lark.Code = "", "", pairingCode()
	if err := h.saveLocked(); err != nil {
		h.st.Lark = prev
		return err
	}
	h.changedLocked()
	return nil
}

func pairingCode() string {
	n, _ := rand.Int(rand.Reader, big.NewInt(900000))
	return fmt.Sprint(100000 + n.Int64())
}

// mirrorLocked reports whether reminders also go to the bound Feishu chat.
func (h *Host) mirrorLocked() bool {
	l := h.st.Lark
	return l.On && l.Mirror && l.Owner != "" && l.Chat != ""
}

func (h *Host) setLarkStatus(status string, isErr bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.larkStatus == status && h.larkErr == isErr {
		return
	}
	h.larkStatus, h.larkErr = status, isErr
	h.changedLocked()
}

// larkRestartLocked stops the consumer and starts it again when on.
func (h *Host) larkRestartLocked() {
	if h.larkStop != nil {
		h.larkStop()
		h.larkStop = nil
	}
	if !h.st.Lark.On {
		h.larkStatus, h.larkErr = "未启用", false
		return
	}
	ctx, cancel := context.WithCancel(h.ctx)
	h.larkStop = cancel
	h.larkStatus, h.larkErr = "正在连接…", false
	h.wg.Add(1)
	go func() { defer h.wg.Done(); h.larkRun(ctx) }()
}

// larkCLI resolves the configured path, the managed install, then the
// existing PATH and usual install places (Finder apps have a short PATH).
func (h *Host) larkCLI() (string, error) {
	h.mu.Lock()
	cli := h.st.Lark.CLI
	h.mu.Unlock()
	if cli != "" {
		if _, err := os.Stat(cli); err != nil {
			return "", fmt.Errorf("找不到 %s", cli)
		}
		return cli, nil
	}
	data := h.cfg.DataDir
	if data == "" {
		data = os.Getenv("ALCOVE_DATA_DIR")
	}
	if p := managedLarkCLI(data); p != "" {
		return p, nil
	}
	if p, err := exec.LookPath("lark-cli"); err == nil {
		return p, nil
	}
	for _, dir := range extraPath() {
		p := filepath.Join(dir, "lark-cli")
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p, nil
		}
	}
	return "", fmt.Errorf("没有找到 lark-cli：请先安装，或在下面填它的完整路径")
}

func extraPath() []string {
	home, _ := os.UserHomeDir()
	return []string{"/opt/homebrew/bin", "/usr/local/bin", filepath.Join(home, ".npm-global", "bin"), filepath.Join(home, ".local", "bin"),
		filepath.Join(home, ".bun", "bin"), filepath.Join(home, ".volta", "bin"), filepath.Join(home, "go", "bin")}
}

// larkCmd runs lark-cli with the update notices off and a PATH that has
// its own directory (a script needs its interpreter next to it).
func larkCmd(ctx context.Context, cli string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, cli, args...)
	path := strings.Join(append([]string{filepath.Dir(cli)}, extraPath()...), string(os.PathListSeparator)) + string(os.PathListSeparator) + os.Getenv("PATH")
	cmd.Env = append(os.Environ(), "PATH="+path, "LARKSUITE_CLI_NO_UPDATE_NOTIFIER=1", "LARKSUITE_CLI_NO_SKILLS_NOTIFIER=1")
	return cmd
}

// larkCheck makes sure lark-cli is signed in as a bot and allows nothing
// else.
func larkCheck(ctx context.Context, cli string) error {
	out, err := larkCmd(ctx, cli, "auth", "status").Output()
	if err != nil {
		return fmt.Errorf("lark-cli auth status 失败：%v", err)
	}
	var st struct {
		AppID      string `json:"appId"`
		Identities struct {
			Bot struct {
				Status string `json:"status"`
			} `json:"bot"`
		} `json:"identities"`
	}
	if i := bytes.IndexByte(out, '{'); i < 0 || json.Unmarshal(out[i:], &st) != nil || st.AppID == "" {
		return fmt.Errorf("lark-cli 还没有配置飞书应用：先运行 lark-cli config init")
	}
	if st.Identities.Bot.Status != "ready" {
		return fmt.Errorf("lark-cli 的机器人身份还不可用（%s）", st.Identities.Bot.Status)
	}
	mode, err := larkCmd(ctx, cli, "config", "strict-mode").Output()
	if err != nil || !strings.Contains(string(mode), "bot") {
		return fmt.Errorf("lark-cli 要设成只用机器人身份：运行 lark-cli config strict-mode bot")
	}
	return nil
}

// larkRun keeps the event consumer running until ctx ends, backing off
// after failures.
func (h *Host) larkRun(ctx context.Context) {
	back := time.Second
	for ctx.Err() == nil {
		began := time.Now()
		err := h.larkConsume(ctx)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			h.setLarkStatus(err.Error(), true)
			h.logf("warn", "feishu channel: %v", err)
		}
		if time.Since(began) > time.Minute {
			back = time.Second
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(back):
		}
		back = min(back*2, time.Minute)
	}
}

func (h *Host) larkConsume(ctx context.Context) error {
	cli, err := h.larkCLI()
	if err != nil {
		return err
	}
	check, cancel := context.WithTimeout(ctx, 30*time.Second)
	err = larkCheck(check, cli)
	cancel()
	if err != nil {
		return err
	}
	cmd := larkCmd(ctx, cli, "event", "consume", "im.message.receive_v1", "--as", "bot")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("启动 lark-cli 失败：%v", err)
	}
	last := ""
	done := make(chan struct{})
	go func() {
		defer close(done)
		sc := bufio.NewScanner(stderr)
		for sc.Scan() {
			line := sc.Text()
			last = line
			if strings.HasPrefix(line, "[event] ready") {
				h.setLarkStatus("已连接", false)
			}
		}
	}()
	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 64*1024), 1<<20)
	for sc.Scan() {
		h.larkMessage(ctx, sc.Bytes())
	}
	<-done
	err = cmd.Wait()
	if ctx.Err() != nil {
		return nil
	}
	return fmt.Errorf("飞书事件连接断开了（%v）：%s", err, last)
}

// larkMessage takes one event: the pairing code from anyone while unbound,
// otherwise direct messages from the bound person only.
func (h *Host) larkMessage(ctx context.Context, line []byte) {
	var ev larkEvent
	if json.Unmarshal(line, &ev) != nil || ev.MessageID == "" || ev.ChatType != "p2p" || ev.SenderType != "user" {
		return
	}
	text := strings.TrimSpace(ev.Content)
	at := h.cfg.Now()
	if ms, err := parseMillis(ev.CreateTime); err == nil {
		at = ms
	}
	h.mu.Lock()
	// The channel was turned off or restarted after this line was read: the
	// consumer's context is cancelled under h.mu, so nothing read before
	// that gets in afterwards.
	if !h.st.Lark.On || ctx.Err() != nil {
		h.mu.Unlock()
		return
	}
	l := &h.st.Lark
	if l.Seen == nil {
		l.Seen = map[string]time.Time{}
	}
	if _, seen := l.Seen[ev.MessageID]; seen {
		h.mu.Unlock()
		return
	}
	for id, t := range l.Seen {
		if h.cfg.Now().Sub(t) > keep {
			delete(l.Seen, id)
		}
	}
	l.Seen[ev.MessageID] = h.cfg.Now()
	switch {
	case l.Owner == "" && l.Code != "" && text == l.Code:
		l.Owner, l.Chat, l.Code = ev.SenderID, ev.ChatID, ""
		h.saveLocked()
		h.changedLocked()
		h.mu.Unlock()
		h.logf("info", "feishu channel bound")
		h.larkReply(ctx, ev.MessageID, "bind-"+ev.MessageID, "已绑定。之后在这里给我发消息，就和在 Alcove 里跟日常助手说话一样。")
		return
	case l.Owner == "" || ev.SenderID != l.Owner:
		h.saveLocked()
		h.mu.Unlock()
		return
	}
	l.Chat = ev.ChatID
	thread := "lark:" + ev.ChatID
	h.st.Backlog = append(h.st.Backlog, Trigger{
		ID: "lark-" + ev.MessageID, Source: larkSource, Threads: []ThreadRef{{Source: larkSource, ID: thread}},
		Actor: json.RawMessage(fmt.Sprintf(`{"source":%q,"id":%q,"name":"我"}`, larkSource, ev.SenderID)), Human: true, Addressed: "direct",
		At: at.UTC().Format(time.RFC3339Nano), Text: text,
		Channel: &ChannelRef{Source: larkSource, Thread: thread, Address: map[string]string{"chatId": ev.ChatID, "messageId": ev.MessageID}},
		Meta:    map[string]any{"chatId": ev.ChatID, "messageId": ev.MessageID},
	})
	h.st.Tidy.Pending = true
	h.activity = h.cfg.Now()
	h.saveLocked()
	h.mu.Unlock()
	h.poke()
}

// larkChannel decodes a Feishu ChannelRef.
func larkChannel(raw json.RawMessage) (ChannelRef, bool) {
	var ch ChannelRef
	if len(raw) == 0 || json.Unmarshal(raw, &ch) != nil || ch.Source != larkSource || ch.Address["chatId"] == "" {
		return ChannelRef{}, false
	}
	return ch, true
}

func parseMillis(s string) (time.Time, error) {
	var ms int64
	if _, err := fmt.Sscan(s, &ms); err != nil || ms <= 0 {
		return time.Time{}, fmt.Errorf("bad time %q", s)
	}
	return time.UnixMilli(ms), nil
}

// larkReply answers a message in its chat; failures are logged.
func (h *Host) larkReply(ctx context.Context, messageID, key, text string) error {
	cli, err := h.larkCLI()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	out, err := larkCmd(ctx, cli, "im", "+messages-reply", "--as", "bot", "--message-id", messageID, "--markdown", text, "--idempotency-key", key).CombinedOutput()
	if err != nil {
		h.logf("warn", "feishu reply: %v: %s", err, clipBytes(out))
		return fmt.Errorf("飞书回复失败：%v", err)
	}
	return nil
}

// larkPush sends text to chat, which must still be the bound one: what was
// meant for a person bound before is not sent to whoever is bound now.
// Failures are logged.
func (h *Host) larkPush(ctx context.Context, chat, text string) error {
	h.mu.Lock()
	bound, on := h.st.Lark.Chat, h.st.Lark.On
	h.mu.Unlock()
	switch {
	case !on:
		return fmt.Errorf("飞书通道已关闭")
	case bound == "":
		return fmt.Errorf("飞书还没有绑定")
	case chat != bound:
		return fmt.Errorf("飞书已改绑，不发给新绑定的人")
	}
	cli, err := h.larkCLI()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	out, err := larkCmd(ctx, cli, "im", "+messages-send", "--as", "bot", "--chat-id", chat, "--text", text).CombinedOutput()
	if err != nil {
		h.logf("warn", "feishu send: %v: %s", err, clipBytes(out))
		return fmt.Errorf("飞书发送失败：%v", err)
	}
	return nil
}

// larkSend is channel.send for a Feishu conversation: a reply to the message
// it answers, else a message to the chat.
func (h *Host) larkSend(ctx context.Context, m OutboxMessage, ch ChannelRef) (any, error) {
	text := m.Text
	for _, a := range m.Actions {
		if a.Kind == "deeplink" && a.URL != "" {
			text += fmt.Sprintf("\n[%s](%s)", a.Label, a.URL)
		}
	}
	if answerable(m.Actions) {
		text += "\n\n（需要你确认的事请到 Alcove 的日常助手里处理）"
	}
	h.mu.Lock()
	on, chat := h.st.Lark.On, h.st.Lark.Chat
	h.mu.Unlock()
	switch {
	case !on:
		// Turned off while the reply was being written or retried.
		return map[string]string{"status": "dropped", "reason": "the Feishu channel is turned off"}, nil
	case chat == "" || ch.Address["chatId"] != chat:
		// Unbound, or bound to someone else, meanwhile: the message was for
		// the person bound before.
		return map[string]string{"status": "dropped", "reason": "the Feishu binding changed"}, nil
	}
	var err error
	if id := ch.Address["messageId"]; id != "" {
		err = h.larkReply(ctx, id, m.ID, text)
	} else {
		err = h.larkPush(ctx, ch.Address["chatId"], text)
	}
	if err != nil {
		return nil, jsonrpc.Errorf(CodeRetryLater, "%v", err)
	}
	return map[string]string{"status": "sent"}, nil
}

func clipBytes(b []byte) string {
	s := strings.TrimSpace(string(b))
	if len(s) > 500 {
		s = clipUTF8(s, 500) + "…"
	}
	return s
}

package host

import (
	"context"
	"crypto/cipher"
	"errors"
	"fmt"
	"io/fs"
	"sync"
	"time"

	"github.com/yiyiSmallti/precinct-dovetail/plugins/alcove/daily/internal/im"
)

// IMTransport connects the personal host to QQ and WeChat. Listen only
// delivers private chats from humans. The host verifies the owner of a chat.
type IMTransport struct {
	Pair   func(context.Context, string, func(im.Credentials) error) error
	Save   func(string, im.Credentials) error
	Load   func(string) (im.Credentials, error)
	Delete func(string) error
	Listen func(context.Context, string, im.Credentials, string, func([]im.Message, string) error, func()) error
	Reply  func(context.Context, string, im.Credentials, im.Message, string, string) error
}

func NativeIMTransport(dataDir string) *IMTransport {
	secrets := im.NewCredentialStore(dataDir)
	return &IMTransport{Pair: im.Pair, Save: secrets.Save, Load: secrets.Load, Delete: secrets.Delete, Listen: im.Listen, Reply: im.Reply}
}

const (
	QQ     = im.QQ
	WeChat = im.WeChat
)

func isIM(source string) bool { return source == QQ || source == WeChat }

// imBinding and imTarget are private to the personal host. A Trigger carries
// only a reference to its reply target. The provider cursor and context token
// never pass through engine RPC or UI contributions.
type imBinding struct {
	Removing   bool                `json:"removing,omitempty"`
	On         bool                `json:"on,omitempty"`
	Expired    bool                `json:"expired,omitempty"`
	BoundAt    time.Time           `json:"boundAt,omitzero"`
	Generation string              `json:"generation,omitempty"`
	AccountID  string              `json:"accountId,omitempty"`
	Owner      string              `json:"owner,omitempty"`
	Chat       string              `json:"chat,omitempty"`
	Code       string              `json:"code,omitempty"`
	Cursor     string              `json:"cursor,omitempty"`
	Targets    map[string]imTarget `json:"targets,omitempty"`
}

type imTarget struct {
	ID            string    `json:"id"`
	SealedContext []byte    `json:"sealedContext,omitempty"`
	At            time.Time `json:"at"`
	SeenAt        time.Time `json:"seenAt"`
}

type IMView struct {
	Configured bool
	Removing   bool
	On         bool
	Bound      bool
	Pairing    bool
	Expired    bool
	Code       string
	Status     string
	Error      bool
}

type imWorker struct {
	done          chan struct{}
	sends         sync.WaitGroup
	ctx           context.Context
	stop          context.CancelFunc
	status        string
	failed        bool
	pair          bool
	loaded        bool
	creds         im.Credentials
	contextCipher cipher.AEAD
}

func (h *Host) imViewLocked(channel string) IMView {
	b := h.st.IM[channel]
	v := IMView{Configured: b.Generation != "", Removing: b.Removing, On: b.On, Bound: b.Owner != "", Expired: b.Expired, Status: "未连接"}
	switch {
	case b.Removing:
		v.Status, v.Error = "已解除绑定，仍需清除凭据", true
	case b.Expired:
		v.Status, v.Error = "登录已失效，请重新连接", true
	case v.Configured && !v.On:
		v.Status = "已暂停"
	}
	if w := h.imWorkers[channel]; w != nil {
		v.Status, v.Error, v.Pairing = w.status, w.failed, w.pair
	}
	if v.On && !v.Expired && !v.Pairing {
		v.Code = b.Code
	}
	return v
}

func (h *Host) checkIMLocked(channel string) error {
	if h.cfg.IM == nil || h.cfg.OrgListener != nil || !isIM(channel) {
		return fmt.Errorf("此助手不支持消息通道 %q", channel)
	}
	return h.ctx.Err()
}

func (h *Host) stopIMLocked(channel string) {
	if w := h.imWorkers[channel]; w != nil {
		w.stop()
		h.imStopped[channel] = w.done
		delete(h.imWorkers, channel)
	}
}

func (h *Host) startIMWorkerLocked(channel, status string, pairing bool, run func(*imWorker)) {
	h.stopIMLocked(channel)
	previous := h.imStopped[channel]
	ctx, cancel := context.WithCancel(h.ctx)
	w := &imWorker{ctx: ctx, stop: cancel, status: status, pair: pairing, failed: run == nil, done: make(chan struct{})}
	h.imWorkers[channel] = w
	h.wg.Add(1)
	go func() {
		defer h.wg.Done()
		defer close(w.done)
		defer w.sends.Wait()
		// Keep cancellations ordered across rapid reconfigurations. New
		// transport work starts after the prior listener and sends exit.
		if previous != nil {
			<-previous
		}
		if run != nil && ctx.Err() == nil {
			run(w)
		}
	}()
}

// PairIM opens the provider's local browser setup.
func (h *Host) PairIM(channel string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.checkIMLocked(channel); err != nil {
		return err
	}
	if w := h.imWorkers[channel]; w != nil && w.pair {
		return nil
	}
	h.startIMWorkerLocked(channel, "请在浏览器中完成连接", true, func(w *imWorker) {
		h.runIMPair(channel, w)
	})
	h.changedLocked()
	return nil
}

func (h *Host) runIMPair(channel string, w *imWorker) {
	ctx, cancel := context.WithTimeout(w.ctx, 5*time.Minute)
	defer cancel()
	var saved bool
	var saveErr error
	_ = h.cfg.IM.Pair(ctx, channel, func(c im.Credentials) error {
		h.mu.Lock()
		defer h.mu.Unlock()
		if err := ctx.Err(); err != nil {
			return err
		}
		if saved {
			return errors.New("消息通道已保存")
		}
		saveErr = h.replaceIMLocked(channel, c)
		saved = saveErr == nil
		return saveErr
	})
	h.mu.Lock()
	defer h.mu.Unlock()
	if w.ctx.Err() != nil {
		return
	}
	problem := ""
	if !saved {
		switch {
		case saveErr != nil:
			problem = saveErr.Error()
		case errors.Is(ctx.Err(), context.DeadlineExceeded):
			problem = "连接超时，请重试"
		default:
			problem = "连接未完成，请重试"
		}
		h.logf("warn", "%s setup did not complete", channel)
	}
	h.listenIMLocked(channel, problem)
	h.changedLocked()
}

// The OS keyring and host file cannot commit together. Fence the old
// generation on disk first. If the replacement fails, restore the previous
// keyring entry before restoring its routing state. An interruption before
// either commit leaves the channel disconnected with a cleanup action.
func (h *Host) replaceIMLocked(channel string, c im.Credentials) error {
	if channel == WeChat && c.BotToken == "" {
		return errors.New("微信凭据缺少机器人令牌，请重新连接")
	}
	prev := h.st.IM[channel]
	backup, err := h.cfg.IM.Load(channel)
	hadBackup := err == nil
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return errors.New("无法读取原消息通道凭据，请重试")
	}
	if err := h.storeIMLocked(channel, imBinding{Removing: true}); err != nil {
		return errors.New("无法保存消息通道设置")
	}
	// BotID names the transport account. The human sender is bound by
	// the private-chat code in a later, committed batch.
	b := imBinding{On: true, Generation: newID(), AccountID: imAccountID(channel, c), Code: pairingCode()}
	problem := "无法保存消息通道凭据"
	if err := h.cfg.IM.Save(channel, c); err == nil {
		if err := h.storeIMLocked(channel, b); err == nil {
			return nil
		}
		problem = "无法保存消息通道设置"
	}
	if err := h.restoreIMLocked(channel, prev, backup, hadBackup); err != nil {
		return errors.New(problem + "，请清除凭据或重新连接")
	}
	return errors.New(problem)
}

func (h *Host) restoreIMLocked(channel string, prev imBinding, backup im.Credentials, hadBackup bool) error {
	current, err := h.cfg.IM.Load(channel)
	if hadBackup && (err != nil || current != backup) {
		if err := h.cfg.IM.Save(channel, backup); err != nil {
			return err
		}
	}
	if !hadBackup && !errors.Is(err, fs.ErrNotExist) {
		if err := h.cfg.IM.Delete(channel); err != nil {
			return err
		}
	}
	return h.storeIMLocked(channel, prev)
}

func (h *Host) CancelIMPair(channel string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.checkIMLocked(channel); err != nil {
		return err
	}
	if w := h.imWorkers[channel]; w != nil && w.pair {
		h.listenIMLocked(channel, "")
		h.changedLocked()
	}
	return nil
}

// SetIM pauses or resumes the listener with the existing owner and cursor.
func (h *Host) SetIM(channel string, on bool) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.checkIMLocked(channel); err != nil {
		return err
	}
	b := h.st.IM[channel]
	if b.Generation == "" || (on && b.Expired) {
		return errors.New("请先连接消息通道")
	}
	if b.On != on {
		b.On = on
		if err := h.storeIMLocked(channel, b); err != nil {
			return err
		}
		h.listenIMLocked(channel, "")
		h.changedLocked()
	}
	return nil
}

// UnbindIM revokes the binding and then removes its provider credentials.
func (h *Host) UnbindIM(channel string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.checkIMLocked(channel); err != nil {
		return err
	}
	if err := h.storeIMLocked(channel, imBinding{Removing: true}); err != nil {
		return err
	}
	h.stopIMLocked(channel)
	if err := h.cfg.IM.Delete(channel); err != nil {
		h.changedLocked()
		return errors.New("已解除绑定，删除消息通道凭据失败，请重试")
	}
	err := h.storeIMLocked(channel, imBinding{})
	h.changedLocked()
	return err
}

func (h *Host) storeIMLocked(channel string, b imBinding) error {
	prev, existed := h.st.IM[channel]
	if b.Generation == "" && !b.Removing {
		delete(h.st.IM, channel)
	} else {
		h.st.IM[channel] = b
	}
	if err := h.saveLocked(); err != nil {
		if existed {
			h.st.IM[channel] = prev
		} else {
			delete(h.st.IM, channel)
		}
		return err
	}
	return nil
}

func (h *Host) listenIMLocked(channel, problem string) {
	h.stopIMLocked(channel)
	if h.cfg.IM == nil || h.cfg.OrgListener != nil || h.ctx.Err() != nil {
		return
	}
	b := h.st.IM[channel]
	if b.Generation == "" || !b.On || b.Expired {
		if problem != "" {
			h.startIMWorkerLocked(channel, problem, false, nil)
		}
		return
	}
	status := "正在连接…"
	if problem != "" {
		status = problem + "，正在恢复先前的连接"
	}
	h.startIMWorkerLocked(channel, status, false, func(w *imWorker) {
		h.runIM(channel, w)
	})
}

func (h *Host) runIM(channel string, w *imWorker) {
	creds, err := h.cfg.IM.Load(channel)
	var contextCipher cipher.AEAD
	if err == nil && channel == WeChat {
		contextCipher, err = weChatContextCipher(creds.BotToken)
	}
	h.mu.Lock()
	if w.ctx.Err() != nil {
		h.mu.Unlock()
		return
	}
	if err != nil {
		w.status, w.failed = "无法读取凭据，请重新连接", true
		h.changedLocked()
		h.mu.Unlock()
		return
	}
	if b := h.st.IM[channel]; b.AccountID != imAccountID(channel, creds) {
		w.status, w.failed = "凭据所属账号已变化，请重新连接", true
		h.changedLocked()
		h.mu.Unlock()
		return
	}
	w.creds, w.contextCipher, w.loaded = creds, contextCipher, true
	h.mu.Unlock()
	backoff := time.Second
	for w.ctx.Err() == nil {
		h.mu.Lock()
		cursor := h.st.IM[channel].Cursor
		h.mu.Unlock()
		ready := false
		err := h.cfg.IM.Listen(w.ctx, channel, creds, cursor, func(items []im.Message, next string) error {
			return h.commitIM(w, channel, items, next)
		}, func() {
			h.mu.Lock()
			defer h.mu.Unlock()
			ready = true
			if w.ctx.Err() == nil && (w.failed || w.status != "已连接") {
				w.status, w.failed = "已连接", false
				h.changedLocked()
			}
		})
		if w.ctx.Err() != nil {
			return
		}
		if errors.Is(err, im.ErrSessionExpired) {
			h.expireIM(channel, w)
			return
		}
		h.mu.Lock()
		if w.ctx.Err() == nil {
			w.status, w.failed = "连接已断开，正在重试", true
			h.changedLocked()
		}
		if ready {
			backoff = time.Second
		}
		h.mu.Unlock()
		select {
		case <-w.ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, time.Minute)
	}
}

func imAccountID(channel string, c im.Credentials) string {
	if channel == QQ {
		return c.AppID
	}
	return c.BotID
}

func (h *Host) expireIM(channel string, w *imWorker) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if w.ctx.Err() != nil {
		return
	}
	b := h.st.IM[channel]
	b.Expired = true
	h.st.IM[channel] = b
	h.stopIMLocked(channel)
	h.saveLocked()
	h.changedLocked()
}

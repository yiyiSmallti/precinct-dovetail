package host

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/yiyiSmallti/precinct-dovetail/plugins/alcove/daily/internal/im"
	"github.com/yiyiSmallti/precinct-dovetail/sdk/alcove-plugin-go/jsonrpc"
)

// commitIM acknowledges a provider batch only after its cursor, dedup
// entries, reply targets and Trigger backlog have been written together.
func (h *Host) commitIM(w *imWorker, channel string, items []im.Message, next string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := w.ctx.Err(); err != nil {
		return err
	}
	b := h.st.IM[channel]
	now := h.cfg.Now()
	code := b.Code
	prevBacklog, prevTidy, prevActivity := len(h.st.Backlog), h.st.Tidy.Pending, h.activity
	var targets map[string]imTarget
	for _, m := range items {
		text := strings.TrimSpace(m.Text)
		if m.ID == "" || m.Sender == "" || m.Chat == "" || text == "" {
			continue
		}
		at := m.At
		if at.IsZero() {
			at = now
		}
		id := imTriggerID(channel, b.Generation, m.ID)
		if _, seen := b.Targets[id]; seen {
			continue
		}
		if _, seen := targets[id]; seen {
			continue
		}
		pairing := b.Owner == "" && code != "" && text == code
		if pairing {
			b.Owner, b.Chat, b.Code, b.BoundAt = m.Sender, m.Chat, "", at
		} else if b.Owner != m.Sender || b.Chat != m.Chat || at.Before(b.BoundAt) || (code != "" && text == code) {
			continue
		}
		if targets == nil {
			targets = make(map[string]imTarget)
			for ref, target := range b.Targets {
				if now.Sub(target.SeenAt) <= keep {
					targets[ref] = target
				}
			}
		}
		if pairing {
			// Remember the pairing event for deduplication. Its code and
			// reply token have no reason to leave the pairing flow.
			targets[id] = imTarget{SeenAt: now}
			continue
		}
		target := imTarget{ID: m.ID, At: at, SeenAt: now}
		if channel == WeChat && m.ContextToken != "" {
			target.SealedContext = w.contextCipher.Seal(nil, nil, []byte(m.ContextToken), imContextAAD(channel, id, m.ID))
		}
		targets[id] = target
		thread := channel + ":" + b.Generation
		actor, _ := json.Marshal(Actor{Source: channel, ID: m.Sender, Name: "我"})
		h.st.Backlog = append(h.st.Backlog, Trigger{
			ID: id, Source: channel, Threads: []ThreadRef{{Source: channel, ID: thread}},
			Actor: actor, Human: true, Addressed: "direct", At: at.UTC().Format(time.RFC3339Nano), Text: text,
			Channel: &ChannelRef{Source: channel, Thread: thread, Address: map[string]string{"binding": b.Generation, "replyRef": id}},
			Meta:    map[string]any{},
		})
	}
	if targets == nil && b.Cursor == next {
		return nil
	}
	if targets != nil {
		b.Targets = targets
	}
	bound := h.st.IM[channel].Owner == "" && b.Owner != ""
	queued := len(h.st.Backlog) > prevBacklog
	if queued {
		h.st.Tidy.Pending, h.activity = true, now
	}
	b.Cursor = next
	if err := h.storeIMLocked(channel, b); err != nil {
		h.st.Backlog = h.st.Backlog[:prevBacklog]
		h.st.Tidy.Pending, h.activity = prevTidy, prevActivity
		return err
	}
	if bound {
		h.changedLocked()
	}
	if queued {
		h.poke()
	}
	return nil
}

func imTriggerID(channel, binding, id string) string {
	key := sha256.Sum256([]byte(binding + "\x00" + id))
	return channel + "-" + hex.EncodeToString(key[:])
}

func imChannel(raw json.RawMessage) (ChannelRef, bool) {
	var ch ChannelRef
	if json.Unmarshal(raw, &ch) != nil || !isIM(ch.Source) {
		return ChannelRef{}, false
	}
	return ch, true
}

// imSend uses the original private reply target and the active binding's
// credentials. Cancelling that binding also cancels in-flight requests.
func (h *Host) imSend(request context.Context, m OutboxMessage, ch ChannelRef) (any, error) {
	dropped := map[string]string{"status": "dropped", "reason": "the private chat or reply target is unavailable"}
	sent := map[string]string{"status": "sent"}
	h.mu.Lock()
	b := h.st.IM[ch.Source]
	ref := ch.Address["replyRef"]
	target := b.Targets[ref]
	w := h.imWorkers[ch.Source]
	if h.cfg.IM == nil || h.cfg.OrgListener != nil || !b.On || b.Expired || b.Owner == "" ||
		b.Generation != ch.Address["binding"] || target.ID == "" {
		h.mu.Unlock()
		return dropped, nil
	}
	if w == nil || !w.loaded || w.ctx.Err() != nil {
		h.mu.Unlock()
		return nil, jsonrpc.Errorf(CodeRetryLater, "the private channel is connecting")
	}
	w.sends.Add(1)
	defer w.sends.Done()
	creds, contextCipher := w.creds, w.contextCipher
	h.mu.Unlock()

	interrupted := func() (any, error) {
		h.mu.Lock()
		defer h.mu.Unlock()
		current := h.st.IM[ch.Source]
		if !current.On || current.Expired || current.Generation != b.Generation {
			return dropped, nil
		}
		return nil, jsonrpc.Errorf(CodeRetryLater, "the private channel reply was interrupted")
	}
	ctx, cancel := context.WithTimeout(w.ctx, time.Minute)
	stop := context.AfterFunc(request, cancel)
	defer func() { stop(); cancel() }()
	if request.Err() != nil {
		cancel()
	}
	if w.ctx.Err() != nil {
		return interrupted()
	}
	text := m.Text
	for _, a := range m.Actions {
		if a.Kind == "deeplink" && a.URL != "" {
			text += "\n" + a.Label + "：" + a.URL
		}
	}
	if answerable(m.Actions) {
		if _, err := h.post(ctx, m); err != nil {
			if w.ctx.Err() != nil {
				return interrupted()
			}
			return nil, err
		}
		hint := "请打开 Alcove 里的助手对话查看卡片并操作。"
		if m.Settlement == "report" {
			text = hint
		} else {
			text += "\n\n" + hint
		}
	}
	if w.ctx.Err() != nil {
		return interrupted()
	}
	if ctx.Err() != nil {
		return nil, jsonrpc.Errorf(CodeRetryLater, "the private channel reply was interrupted")
	}
	msg := im.Message{ID: target.ID, Sender: b.Owner, Chat: b.Chat, At: target.At}
	if ch.Source == WeChat {
		plain, err := contextCipher.Open(nil, nil, target.SealedContext, imContextAAD(ch.Source, ref, target.ID))
		if err != nil {
			return dropped, nil
		}
		msg.ContextToken = string(plain)
	}
	err := h.cfg.IM.Reply(ctx, ch.Source, creds, msg, m.ID, text)
	switch {
	case err == nil:
		return sent, nil
	case w.ctx.Err() != nil:
		return interrupted()
	case errors.Is(err, im.ErrSessionExpired):
		h.expireIM(ch.Source, w)
		return dropped, nil
	default:
		// Transport errors can carry provider data. Keep the engine and
		// plugin logs free of credentials, context tokens and raw payloads.
		return nil, jsonrpc.Errorf(CodeRetryLater, "the private channel reply failed")
	}
}

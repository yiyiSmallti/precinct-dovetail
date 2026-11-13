package host

import (
	"fmt"
	"time"
)

// Reminder cards. A reminder that comes due is shown as a card the person
// can answer without typing: 完成, or put it off by ten minutes, an hour, or
// to nine tomorrow morning. A put-off reminder is the host's own timer
// (Snoozes): the engine is not woken for it, and it comes back as a new
// card. Reminders asked for in an org conversation stay plain messages there.

type reminder struct {
	Text     string    `json:"text"`
	Late     string    `json:"late,omitempty"` // the original time, when shown late
	At       time.Time `json:"at"`
	Answered string    `json:"answered,omitempty"` // what the person chose
	LarkChat string    `json:"larkChat,omitempty"` // the Feishu chat it also went to, and so do its snoozes
}

// Snooze is a reminder put off from its card.
type Snooze struct {
	ID       string    `json:"id"`
	At       time.Time `json:"at"`
	Text     string    `json:"text"`
	LarkChat string    `json:"larkChat,omitempty"`
}

// snoozeChoices are the card's buttons after 完成.
var snoozeChoices = []struct{ ID, Label string }{
	{"snooze:10m", "10 分钟后"},
	{"snooze:1h", "1 小时后"},
	{"snooze:tomorrow", "明天早上"},
}

// remindLocked shows a due reminder as a card.
// larkChat is the Feishu chat it also goes to: kept from when it was asked
// for or mirrored, so a later binding never gets it (larkPush).
func (h *Host) remindLocked(id, text, late, larkChat string, now time.Time) {
	h.st.Reminders[id] = &reminder{Text: text, Late: late, At: now, LarkChat: larkChat}
	h.st.Notices = append(h.st.Notices, notice{ID: id, Text: "⏰ " + text, TS: now, Reminder: true, LarkChat: larkChat})
}

// reminderChatLocked is the Feishu chat for a reminder: the one it was
// asked for in, else the bound one when reminders are mirrored.
func (h *Host) reminderChatLocked(asked string) string {
	if asked == "" && h.mirrorLocked() {
		return h.st.Lark.Chat
	}
	return asked
}

func reminderItem(id string, r *reminder) Item {
	it := Item{ID: id, Title: "⏰ 提醒", Text: r.Text, TS: r.At}
	if r.Late != "" {
		it.Text += "\n\n原定 " + r.Late + "，错过后补发。"
	}
	if r.Answered != "" {
		it.Text += "\n\n" + r.Answered
		return it
	}
	it.Actions = append(it.Actions, Button{ID: "done", Label: "完成", Style: "primary"})
	for _, c := range snoozeChoices {
		it.Actions = append(it.Actions, Button{ID: c.ID, Label: c.Label})
	}
	return it
}

// answerReminderLocked handles a click on a reminder card.
func (h *Host) answerReminderLocked(id, action string) (Item, error) {
	r := h.st.Reminders[id]
	if r.Answered != "" {
		return reminderItem(id, r), nil
	}
	now := h.cfg.Now()
	var at time.Time
	switch action {
	case "done":
		r.Answered = "✅ 已完成"
	case "snooze:10m":
		at = now.Add(10 * time.Minute)
	case "snooze:1h":
		at = now.Add(time.Hour)
	case "snooze:tomorrow":
		y, m, d := now.AddDate(0, 0, 1).Date()
		at = time.Date(y, m, d, 9, 0, 0, 0, now.Location())
	default:
		return Item{}, fmt.Errorf("reminder card has no action %q", action)
	}
	prev := len(h.st.Snoozes)
	if !at.IsZero() {
		h.st.Snoozes = append(h.st.Snoozes, Snooze{ID: newID(), At: at, Text: r.Text, LarkChat: h.reminderChatLocked(r.LarkChat)})
		r.Answered = "稍后提醒：" + whenText(at, now)
	}
	if err := h.saveLocked(); err != nil {
		r.Answered, h.st.Snoozes = "", h.st.Snoozes[:prev]
		return Item{}, fmt.Errorf("could not store the answer: %w", err)
	}
	h.changedLocked()
	h.poke()
	return reminderItem(id, r), nil
}

// snoozesLocked shows put-off reminders that came due and returns how long
// until the next.
func (h *Host) snoozesLocked(now time.Time) time.Duration {
	wait := maxWait
	kept := h.st.Snoozes[:0]
	fired := false
	for _, s := range h.st.Snoozes {
		if d := s.At.Sub(now); d > 0 {
			wait = min(wait, d)
			kept = append(kept, s)
			continue
		}
		h.remindLocked("snooze-"+s.ID, s.Text, "", s.LarkChat, now)
		fired = true
	}
	h.st.Snoozes = kept
	if fired {
		h.saveLocked()
		h.changedLocked()
	}
	return wait
}

// CancelSnooze drops a put-off reminder from the reminders page.
func (h *Host) CancelSnooze(id string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	for i, s := range h.st.Snoozes {
		if s.ID == id {
			h.st.Snoozes = append(h.st.Snoozes[:i], h.st.Snoozes[i+1:]...)
			if err := h.saveLocked(); err != nil {
				return err
			}
			h.changedLocked()
			return nil
		}
	}
	return fmt.Errorf("no snoozed reminder %q", id)
}

// whenText is a time as the person reads it, relative to now.
func whenText(t, now time.Time) string {
	t, now = t.Local(), now.Local()
	switch t.Format(time.DateOnly) {
	case now.Format(time.DateOnly):
		return "今天 " + t.Format("15:04")
	case now.AddDate(0, 0, 1).Format(time.DateOnly):
		return "明天 " + t.Format("15:04")
	}
	return t.Format("01-02 15:04")
}

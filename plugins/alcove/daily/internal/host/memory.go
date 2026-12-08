package host

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// The 记忆 page's part of ADR 0010 I4: 常记, search, editing and adding a
// memory, the diary of day summaries and 「忘掉这一天」. The engine owns all of
// it; a change made here is queued like a removal (memory.edit,
// history.forget) and shows here at once.

// DiaryDay is one day of the engine's diary.sync: its summary once a
// checkpoint covered it, and how many messages its history has.
type DiaryDay struct {
	Day      string `json:"day"`
	Text     string `json:"text,omitempty"`
	Messages int    `json:"messages"`
}

var dayRe = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)

func (h *Host) diarySyncedLocked(raw json.RawMessage) {
	var q struct {
		Days []DiaryDay `json:"days"`
	}
	if json.Unmarshal(raw, &q) != nil {
		return
	}
	out := q.Days[:0]
	for _, d := range q.Days {
		if dayRe.MatchString(d.Day) && !h.removingLocked("forget-day", d.Day) {
			out = append(out, d)
		}
	}
	h.st.Diary = out
	h.saveLocked()
	h.changedLocked()
}

// SetMemoryQuery sets what the 记忆 page lists: the memories whose label or
// text has every word of q; empty lists them all.
func (h *Host) SetMemoryQuery(q string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.memQuery = strings.TrimSpace(q)
	h.changedLocked()
}

// MatchMemory is whether m has every word of q (case-insensitively).
func MatchMemory(m Memory, q string) bool {
	hay := strings.ToLower(m.Label + " " + m.Text)
	for _, w := range strings.Fields(strings.ToLower(q)) {
		if !strings.Contains(hay, w) {
			return false
		}
	}
	return true
}

// EditMemory changes a memory's words or 常记 from the page; an empty id adds
// one. The engine writes a changed memory as a new one, so the next
// memory.sync replaces what is shown here.
func (h *Host) EditMemory(id, label, text string, pinned bool) error {
	label, text = strings.TrimSpace(label), strings.TrimSpace(text)
	if text == "" {
		return fmt.Errorf("记忆的内容不能为空")
	}
	if label == "" {
		label = text
		if r := []rune(label); len(r) > 20 {
			label = string(r[:20])
		}
	}
	if r := []rune(label); len(r) > 80 {
		label = string(r[:80])
	}
	if r := []rune(text); len(r) > 2000 {
		text = string(r[:2000])
	}
	params := map[string]any{"label": label, "text": text, "pinned": pinned}
	h.mu.Lock()
	defer h.mu.Unlock()
	if id != "" {
		i := h.memoryIndexLocked(id)
		if i < 0 {
			return fmt.Errorf("no memory %q", id)
		}
		h.st.Memories[i].Label, h.st.Memories[i].Text, h.st.Memories[i].Pinned = label, text, pinned
	}
	// A change still queued for the same memory takes the new words instead
	// of queuing another: the engine gives an edited memory a new id, so a
	// second edit of the old id (or of a memory only added here) would miss.
	queued := -1
	for i, r := range h.st.Removals {
		if r.Kind != "memory-edit" {
			continue
		}
		var p struct {
			ID string `json:"id"`
		}
		json.Unmarshal(r.Params, &p)
		if id != "" && (p.ID == id || "pending-"+r.ID == id) {
			queued = i
			if p.ID != "" {
				params["id"] = p.ID
			}
			break
		}
	}
	if queued < 0 && strings.HasPrefix(id, "pending-") {
		return fmt.Errorf("no memory %q", id)
	}
	if queued < 0 && id != "" {
		params["id"] = id
	}
	b, _ := json.Marshal(params)
	switch {
	case queued >= 0:
		h.st.Removals[queued].Params = b
	default:
		rid := newID()
		if id == "" {
			shown := Memory{ID: "pending-" + rid, At: h.cfg.Now().UTC().Format(time.RFC3339Nano), Label: label, Text: text, Pinned: pinned, By: "host:owner"}
			h.st.Memories = append([]Memory{shown}, h.st.Memories...)
		}
		h.st.Removals = append(h.st.Removals, Removal{Kind: "memory-edit", ID: rid, Params: b})
	}
	if err := h.saveLocked(); err != nil {
		return err
	}
	h.changedLocked()
	h.poke()
	return nil
}

// cancelPendingMemory deletes a memory added on the page that the engine has
// not been sent yet: its queued creation goes too, so it never reappears.
func (h *Host) cancelPendingMemory(id string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	i := h.memoryIndexLocked(id)
	if i < 0 {
		return fmt.Errorf("no memory %q", id)
	}
	h.st.Memories = append(h.st.Memories[:i], h.st.Memories[i+1:]...)
	removals := h.st.Removals[:0:0]
	for _, r := range h.st.Removals {
		if !(r.Kind == "memory-edit" && "pending-"+r.ID == id) {
			removals = append(removals, r)
		}
	}
	h.st.Removals = removals
	if err := h.saveLocked(); err != nil {
		return err
	}
	h.changedLocked()
	return nil
}

func (h *Host) memoryIndexLocked(id string) int {
	for i, m := range h.st.Memories {
		if m.ID == id {
			return i
		}
	}
	return -1
}

// ForgetDay is 「忘掉这一天」: the day leaves the diary and the memories
// written that day leave the page at once; the engine forgets them, takes
// the day out of its history index and the main Session's context.
func (h *Host) ForgetDay(day string) error {
	if !dayRe.MatchString(day) {
		return fmt.Errorf("day %q is not YYYY-MM-DD", day)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.removingLocked("forget-day", day) {
		return nil
	}
	diary := h.st.Diary[:0:0]
	for _, d := range h.st.Diary {
		if d.Day != day {
			diary = append(diary, d)
		}
	}
	memories := h.st.Memories[:0:0]
	for _, m := range h.st.Memories {
		if t, err := time.Parse(time.RFC3339Nano, m.At); err != nil || t.Local().Format(time.DateOnly) != day {
			memories = append(memories, m)
		}
	}
	h.st.Diary, h.st.Memories = diary, memories
	h.st.Removals = append(h.st.Removals, Removal{Kind: "forget-day", ID: day})
	if err := h.saveLocked(); err != nil {
		return err
	}
	h.changedLocked()
	h.poke()
	return nil
}

// forgettingDayLocked is whether the day of at is being forgotten and the
// engine was not told yet.
func (h *Host) forgettingDayLocked(at string) bool {
	t, err := time.Parse(time.RFC3339Nano, at)
	return err == nil && h.removingLocked("forget-day", t.Local().Format(time.DateOnly))
}

package host

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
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

// backfillItemID is the conversation view's item for the main Session's
// first run (ADR 0010 I5): one line, updated as the days go by.
const backfillItemID = "index-backfill"

// backfillView is that line: since when, its text, and the text a post
// last delivered (a failed post leaves Shown behind Text, to retry).
type backfillView struct {
	Since time.Time `json:"since"`
	Text  string    `json:"text"`
	Shown string    `json:"shown,omitempty"`
}

// backfillText is what the conversation view says for a backfill.progress.
func backfillText(state string, done, total int) string {
	switch state {
	case "running":
		return fmt.Sprintf("正在整理以前的对话（第 %d / %d 天）。整理期间照常可以跟我说话。", min(done+1, total), total)
	case "paused":
		return fmt.Sprintf("整理以前的对话暂停了（已整理 %d / %d 天）：写摘要的模型一直没成功，下次说话时我接着整理。", done, total)
	case "done":
		return fmt.Sprintf("以前的对话整理好了：%d 天，每天的摘要在「记忆」页的日记里，原话随时能翻。", total)
	}
	return ""
}

// backfillProgressLocked shows the engine's backfill.progress in the
// conversation view, replacing the line it showed before; a first run after
// one that ended gets a line of its own.
func (h *Host) backfillProgressLocked(raw json.RawMessage) {
	var q struct {
		Done  int    `json:"done"`
		Total int    `json:"total"`
		State string `json:"state"`
	}
	if json.Unmarshal(raw, &q) != nil || q.Total < 1 || q.Done < 0 {
		return
	}
	text := backfillText(q.State, q.Done, q.Total)
	if text == "" || h.cfg.Post == nil {
		return
	}
	v := h.st.Backfill
	if v != nil && v.Text == text && (v.Shown == text || h.backfillPosting) {
		return
	}
	if v == nil || (strings.HasPrefix(v.Text, "以前的对话整理好了") && q.State != "done") {
		v = &backfillView{Since: h.cfg.Now()}
	}
	v.Text = text
	h.st.Backfill = v
	h.saveLocked()
	h.postBackfillLocked()
}

// postBackfillLocked shows the first run's line unless a post already
// delivered it. One post at a time, always the latest line, so a slow post
// never lands after the one that replaced it; a failed post is tried again
// after a pause (1 s doubling to a minute) until it is delivered or a newer
// line replaces it.
func (h *Host) postBackfillLocked() {
	v := h.st.Backfill
	// What was shown may be about to change: a post under way carries an
	// older line, so the latest is queued even when it matches Shown.
	if v == nil || v.Text == "" || (v.Shown == v.Text && !h.backfillPosting) || h.cfg.Post == nil {
		return
	}
	it := Item{ID: backfillItemID + "-" + strconv.FormatInt(v.Since.UnixMilli(), 36), Text: v.Text, TS: v.Since}
	h.backfillNext = &it
	if h.backfillPosting {
		return
	}
	h.backfillPosting = true
	go func() {
		wait := time.Second
		for {
			h.mu.Lock()
			next := h.backfillNext
			h.backfillNext = nil
			if next == nil {
				h.backfillPosting = false
				h.mu.Unlock()
				return
			}
			h.mu.Unlock()
			err := h.cfg.Post(h.ctx, *next)
			h.mu.Lock()
			if err == nil {
				// Shown is what the view now says, older line or not.
				if v := h.st.Backfill; v != nil && next.ID == backfillItemID+"-"+strconv.FormatInt(v.Since.UnixMilli(), 36) {
					v.Shown = next.Text
					h.saveLocked()
				}
				wait = time.Second
				h.mu.Unlock()
				continue
			}
			if h.backfillNext == nil {
				h.backfillNext = next
			}
			h.mu.Unlock()
			h.logf("warn", "showing the first run's progress: %v", err)
			select {
			case <-h.ctx.Done():
				h.mu.Lock()
				h.backfillPosting = false
				h.mu.Unlock()
				return
			case <-time.After(wait):
			}
			wait = min(wait*2, time.Minute)
		}
	}()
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
		// One already sent keeps this change: its answer sees a newer Rev.
		h.st.Removals[queued].Params = b
		h.st.Removals[queued].Rev++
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
	h.dropCreationLocked(id)
	if err := h.saveLocked(); err != nil {
		return err
	}
	h.changedLocked()
	return nil
}

// dropCreationLocked takes back the queued creation of pending memory id:
// not sent yet, it goes; already sent, the engine writes it anyway, so it
// stays and a forget after it takes what it wrote (memoryEditedLocked).
func (h *Host) dropCreationLocked(id string) {
	removals := h.st.Removals[:0:0]
	for _, r := range h.st.Removals {
		switch {
		case !(r.Kind == "memory-edit" && "pending-"+r.ID == id):
			removals = append(removals, r)
		case r.Sent || strings.HasPrefix(h.sending, r.Kind+":"+r.ID+"#"):
			// Sent once (in flight, or its answer lost): the engine may have
			// written it, and with its op a resend changes nothing more. It
			// stays, and a forget after it takes what it wrote.
			removals = append(removals, r, Removal{Kind: "memory", ID: id})
		}
	}
	h.st.Removals = removals
}

// memoryEditedLocked is the engine's answer to a memory.edit sent as tid,
// written as memory id. When the page changed the same memory meanwhile, the
// change still queued now edits that memory: the engine wrote the edit as a
// new one (or made the one added), so the old id is gone.
func (h *Host) memoryEditedLocked(tid, id string) {
	if id == "" {
		return
	}
	// A deletion of the memory queued after this edit deletes what the edit
	// wrote: the old id is gone.
	for _, r := range h.st.Removals {
		// The queued change the answer is for, under any revision: changed
		// again while in flight, it is still the same change.
		if r.Kind != "memory-edit" || !strings.HasPrefix(tid, r.Kind+":"+r.ID+"#") {
			continue
		}
		var sent struct {
			ID string `json:"id"`
		}
		if json.Unmarshal(r.Params, &sent) == nil {
			// A creation's memory was shown as pending-<its id> meanwhile.
			old := sent.ID
			if old == "" {
				old = "pending-" + r.ID
				h.settlePendingLocked(old, id)
			}
			if old != id {
				for i, f := range h.st.Removals {
					if f.Kind == "memory" && f.ID == old {
						h.st.Removals[i].ID = id
					}
				}
			}
		}
		break
	}
	for i, r := range h.st.Removals {
		if r.Kind != "memory-edit" || removalTID(r) == tid || !strings.HasPrefix(tid, r.Kind+":"+r.ID+"#") {
			continue
		}
		var params map[string]any
		if json.Unmarshal(r.Params, &params) != nil {
			return
		}
		params["id"] = id
		h.st.Removals[i].Params, _ = json.Marshal(params)
		return
	}
}

// settlePendingLocked puts the memory the engine wrote in place of its
// pending copy: the copy goes when a sync already brought the memory, or
// takes its id until one does.
func (h *Host) settlePendingLocked(pending, id string) {
	i := h.memoryIndexLocked(pending)
	if i < 0 {
		return
	}
	if h.memoryIndexLocked(id) >= 0 {
		h.st.Memories = append(h.st.Memories[:i], h.st.Memories[i+1:]...)
		return
	}
	h.st.Memories[i].ID = id
}

// queuePersonalHistory hands conversations of the personal workspaces to
// the engine's history index (history.personal), queued like the page's
// changes so an engine that is away gets them later.
func (h *Host) queuePersonalHistory(cs []Conversation) {
	if len(cs) == 0 {
		return
	}
	type message struct {
		Role string `json:"role"`
		Text string `json:"text"`
	}
	type conversation struct {
		ID        string    `json:"id,omitempty"`
		Cut       bool      `json:"cut,omitempty"`
		Workspace string    `json:"workspace"`
		Title     string    `json:"title"`
		UpdatedAt string    `json:"updatedAt"`
		Messages  []message `json:"messages"`
	}
	list := make([]conversation, 0, len(cs))
	for _, c := range cs {
		one := conversation{Workspace: c.Workspace, Title: c.Title, UpdatedAt: c.UpdatedAt, Cut: c.Cut, Messages: []message{}}
		if c.WorkspaceID != "" && c.TaskID != "" {
			one.ID = c.WorkspaceID + "/" + c.TaskID
		}
		for _, m := range c.Messages {
			one.Messages = append(one.Messages, message{Role: m.Role, Text: m.Text})
		}
		list = append(list, one)
	}
	b, err := json.Marshal(map[string]any{"conversations": list})
	if err != nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.st.Removals = append(h.st.Removals, Removal{Kind: "personal-history", ID: newID(), Params: b})
	h.saveLocked()
	h.poke()
}

// forgetQueuedLocked is the index of the first queued 「忘掉这一天」, or -1.
func (h *Host) forgetQueuedLocked() int {
	for i, r := range h.st.Removals {
		if r.Kind == "forget-day" {
			return i
		}
	}
	return -1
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
	var pending []string
	for _, m := range h.st.Memories {
		if t, err := time.Parse(time.RFC3339Nano, m.At); err != nil || t.Local().Format(time.DateOnly) != day {
			memories = append(memories, m)
		} else if strings.HasPrefix(m.ID, "pending-") {
			pending = append(pending, m.ID)
		}
	}
	// One added that day and not written yet would be written after the
	// forget: its creation goes (or a forget follows it, when in flight).
	for _, id := range pending {
		h.dropCreationLocked(id)
	}
	// Messages of that day still waiting for the engine go too: delivered
	// after the forget, they would put the day back into the main Session.
	backlog := h.st.Backlog[:0:0]
	for _, t := range h.st.Backlog {
		if at, err := time.Parse(time.RFC3339Nano, t.At); err == nil && at.Local().Format(time.DateOnly) == day {
			h.orgStoredLocked(t)
			continue
		}
		backlog = append(backlog, t)
	}
	h.st.Diary, h.st.Memories, h.st.Backlog = diary, memories, backlog
	// When the person asked (the engine may hear it after reconnecting, and
	// what is said or written after this stays) and the day's span on this
	// calendar (an engine in another timezone forgets the same messages).
	start, _ := time.ParseInLocation(time.DateOnly, day, time.Local)
	params, _ := json.Marshal(forgetDayParams{Day: day, At: h.cfg.Now().UTC().Format(time.RFC3339Nano),
		Start: start.UTC().Format(time.RFC3339Nano), End: start.AddDate(0, 0, 1).UTC().Format(time.RFC3339Nano)})
	h.st.Removals = append(h.st.Removals, Removal{Kind: "forget-day", ID: day, Params: params})
	if err := h.saveLocked(); err != nil {
		return err
	}
	h.changedLocked()
	h.poke()
	return nil
}

// forgetDayParams is a queued 「忘掉这一天」 as history.forget takes it.
type forgetDayParams struct {
	Day   string `json:"day"`
	At    string `json:"at,omitempty"`
	Start string `json:"start,omitempty"`
	End   string `json:"end,omitempty"`
}

// forgettingDayLocked is whether what was written at at is being forgotten
// and the engine was not told yet: on that day, up to when the person asked.
func (h *Host) forgettingDayLocked(at string) bool {
	t, err := time.Parse(time.RFC3339Nano, at)
	if err != nil {
		return false
	}
	for _, r := range h.st.Removals {
		if r.Kind != "forget-day" || r.ID != t.Local().Format(time.DateOnly) {
			continue
		}
		p := forgetDayParams{At: r.Text}
		if len(r.Params) > 0 && json.Unmarshal(r.Params, &p) != nil || p.At == "" {
			return true
		}
		cut, err := time.Parse(time.RFC3339Nano, p.At)
		if err != nil || !t.After(cut) {
			return true
		}
	}
	return false
}

// ExportMemory exports the memories, 关于我 and the diary as one Markdown
// file (ADR 0010 3.3 导出) into dir, by default the Downloads folder (the home
// folder without one). The memories and days come from the engine, all of
// them (the syncs carry the newest few thousand and a year): the export is
// queued like the page's other changes, starting the engine when it is idle,
// and written when it answers; the page then says where it went.
func (h *Host) ExportMemory(dir string) error {
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return err
		}
		dir = filepath.Join(home, "Downloads")
		if st, err := os.Stat(dir); err != nil || !st.IsDir() {
			dir = home
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.exportingLocked() {
		return nil
	}
	h.st.Removals = append(h.st.Removals, Removal{Kind: "export", ID: newID(), Text: dir})
	h.exported, h.exportErr = "", ""
	if err := h.saveLocked(); err != nil {
		return err
	}
	h.changedLocked()
	h.poke()
	return nil
}

// exportingLocked is whether an export waits for the engine.
func (h *Host) exportingLocked() bool {
	for _, r := range h.st.Removals {
		if r.Kind == "export" {
			return true
		}
	}
	return false
}

// MemoryExport is the engine's answer to memory.export.
type MemoryExport struct {
	Memories []Memory   `json:"memories"`
	Days     []DiaryDay `json:"days"`
}

// exportDirLocked is the folder the queued export tid writes into.
func (h *Host) exportDirLocked(tid string) string {
	for _, r := range h.st.Removals {
		if r.Kind == "export" && removalTID(r) == tid {
			return r.Text
		}
	}
	return ""
}

// exportedLocked writes the export into dir with what the engine sent, once
// the queued export is gone (so the page no longer says it is under way).
func (h *Host) exportedLocked(dir string, data *MemoryExport) {
	if data == nil {
		h.exportErr = "引擎没有给出要导出的内容"
	} else if path, err := writeExport(dir, h.cfg.Now().Local(), data.Memories, data.Days, h.learnViewLocked().Profile); err != nil {
		h.exportErr = err.Error()
	} else {
		h.exported = path
	}
	if h.exportErr != "" {
		h.logf("warn", "memory export: %s", h.exportErr)
	} else {
		h.logf("info", "memory export written to %s", h.exported)
	}
	h.changedLocked()
}

// writeExport writes the Markdown file and returns its path; a file of the
// same name gets a number, never overwritten.
func writeExport(dir string, now time.Time, memories []Memory, diary []DiaryDay, profile []ProfileItem) (string, error) {
	var b strings.Builder
	fmt.Fprintf(&b, "# 记忆导出\n\n导出于 %s。\n", now.Format("2006-01-02 15:04"))
	section := func(title string, pinned bool) {
		fmt.Fprintf(&b, "\n## %s\n\n", title)
		n := 0
		for _, m := range memories {
			if m.Pinned != pinned {
				continue
			}
			n++
			fmt.Fprintf(&b, "- **%s**：%s", m.Label, m.Text)
			var meta []string
			if t, err := time.Parse(time.RFC3339Nano, m.At); err == nil {
				meta = append(meta, "记于 "+t.Local().Format("2006-01-02"))
			}
			if ws, ok := strings.CutPrefix(m.Scope, "workspace:"); ok {
				meta = append(meta, "只用于工作区 "+ws)
			}
			if len(meta) > 0 {
				b.WriteString("（" + strings.Join(meta, "，") + "）")
			}
			b.WriteString("\n")
		}
		if n == 0 {
			b.WriteString("- 无\n")
		}
	}
	section("常记", true)
	section("记忆", false)
	b.WriteString("\n## 关于我\n\n")
	live := 0
	for _, p := range profile {
		if p.RemovedAt == "" {
			live++
			fmt.Fprintf(&b, "- %s\n", p.Text)
		}
	}
	if live == 0 {
		b.WriteString("- 无\n")
	}
	b.WriteString("\n## 日记\n")
	if len(diary) == 0 {
		b.WriteString("\n- 无\n")
	}
	for _, d := range diary {
		fmt.Fprintf(&b, "\n### %s\n\n", d.Day)
		if d.Text != "" {
			b.WriteString(strings.TrimSpace(d.Text) + "\n")
		} else {
			fmt.Fprintf(&b, "这天有 %d 条对话，还没整理成摘要。\n", d.Messages)
		}
	}
	base := "Alcove 记忆 " + now.Format("2006-01-02")
	path := filepath.Join(dir, base+".md")
	for i := 2; ; i++ {
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if os.IsExist(err) {
			path = filepath.Join(dir, fmt.Sprintf("%s (%d).md", base, i))
			continue
		}
		if err != nil {
			return "", err
		}
		_, err = f.WriteString(b.String())
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			os.Remove(path)
			return "", err
		}
		break
	}
	return path, nil
}

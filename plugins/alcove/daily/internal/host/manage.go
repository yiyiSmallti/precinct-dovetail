package host

import (
	"fmt"
	"sort"
	"strings"
	"time"
)

// What the person manages outside the conversation: the reminders and
// schedules the engine set, its memories, and the daily briefing. The host
// keeps a copy of each (schedule.sync, memory.sync) for the settings pages.
// A removal takes effect here at once (a removed schedule never fires) and
// is handed to the engine, which owns both, as schedule.remove or
// memory.forget; until the engine took it, its syncs cannot bring the item
// back.

// View is what the settings pages show.
type View struct {
	Schedules []Schedule
	Memories  []Memory
	// Diary is the day summaries, newest first; MemoryQuery what the
	// 记忆 page's search box holds (memory.go).
	Diary       []DiaryDay
	MemoryQuery string
	// Exported is where the last export of the 记忆 page went.
	Exported string
	// Exporting is whether an export waits for the engine; ExportError is
	// why the last one failed.
	Exporting   bool
	ExportError string
	Briefing    Briefing
	Todos       []Todo
	Snoozes     []Snooze
	// Name is what the SOUL calls the bot (its intro).
	Name      string
	Lark      LarkView
	QQ        IMView
	WeChat    IMView
	Skills    []Skill
	Tidy      TidySettings
	TidyLog   []TidyRecord
	Proposals []ProposalView
	Learn     LearnView
}

// ProposalView is a skill proposal still waiting for an answer.
type ProposalView struct {
	ID string
	Proposal
}

// View returns the current view, schedules by time.
func (h *Host) View() View {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.viewLocked()
}

func (h *Host) viewLocked() View {
	v := View{Memories: append([]Memory(nil), h.st.Memories...), Diary: append([]DiaryDay(nil), h.st.Diary...), MemoryQuery: h.memQuery, Exported: h.exported, Exporting: h.exportingLocked(), ExportError: h.exportErr, Briefing: h.st.Briefing, Todos: append([]Todo(nil), h.st.Todos...),
		Snoozes: append([]Snooze(nil), h.st.Snoozes...), Name: h.identity.Name, Lark: LarkView{LarkState: h.st.Lark, Status: h.larkStatus, Error: h.larkErr}}
	v.Lark.Seen = nil
	v.QQ, v.WeChat = h.imViewLocked(QQ), h.imViewLocked(WeChat)
	v.Skills = h.skillsLocked()
	v.Tidy, v.TidyLog = h.st.Tidy, append([]TidyRecord(nil), h.st.TidyLog...)
	for id, p := range h.st.Proposals {
		if p.Answered == "" {
			v.Proposals = append(v.Proposals, ProposalView{ID: id, Proposal: *p})
		}
	}
	sort.Slice(v.Proposals, func(i, j int) bool { return v.Proposals[i].At.After(v.Proposals[j].At) })
	v.Learn = h.learnViewLocked()
	sort.Slice(v.Learn.Proposals, func(i, j int) bool { return v.Learn.Proposals[i].At.After(v.Learn.Proposals[j].At) })
	sort.Slice(v.Snoozes, func(i, j int) bool { return v.Snoozes[i].At.Before(v.Snoozes[j].At) })
	for _, s := range h.st.Schedules {
		if s.Action.Kind != "wake" {
			v.Schedules = append(v.Schedules, s)
		}
	}
	sort.Slice(v.Schedules, func(i, j int) bool { return v.Schedules[i].At < v.Schedules[j].At })
	return v
}

// changedLocked tells the sidecar the view changed (Config.Changed). One
// delivery runs at a time and always sends the latest view, so an older
// one never lands after a newer.
func (h *Host) changedLocked() {
	if h.cfg.Changed == nil {
		return
	}
	v := h.viewLocked()
	h.latest = &v
	if !h.changing {
		h.changing = true
		go h.deliverChanges()
	}
}

func (h *Host) deliverChanges() {
	for {
		h.mu.Lock()
		v := h.latest
		h.latest = nil
		if v == nil {
			h.changing = false
			h.mu.Unlock()
			return
		}
		h.mu.Unlock()
		h.cfg.Changed(*v)
	}
}

// removingLocked reports whether the person removed kind id here and the
// engine was not told yet.
func (h *Host) removingLocked(kind, id string) bool {
	for _, r := range h.st.Removals {
		if r.Kind == kind && r.ID == id {
			return true
		}
	}
	return false
}

// RemoveSchedule cancels a schedule from the settings page.
func (h *Host) RemoveSchedule(id string) error {
	return h.remove("schedule", id, func() bool {
		_, ok := h.st.Schedules[id]
		delete(h.st.Schedules, id)
		return ok
	})
}

// Forget removes a memory from the settings page.
func (h *Host) Forget(id string) error {
	if strings.HasPrefix(id, "pending-") {
		return h.cancelPendingMemory(id)
	}
	return h.remove("memory", id, func() bool {
		for i, m := range h.st.Memories {
			if m.ID == id {
				h.st.Memories = append(h.st.Memories[:i], h.st.Memories[i+1:]...)
				return true
			}
		}
		return false
	})
}

func (h *Host) remove(kind, id string, drop func() bool) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.removingLocked(kind, id) {
		return nil
	}
	if !drop() {
		return fmt.Errorf("no %s %q", kind, id)
	}
	h.st.Removals = append(h.st.Removals, Removal{Kind: kind, ID: id})
	if err := h.saveLocked(); err != nil {
		return err
	}
	h.changedLocked()
	h.poke()
	return nil
}

// SetBriefing turns the daily briefing on or off and sets its time
// ("15:04"). Turned on after today's time has passed, the first briefing
// comes tomorrow.
func (h *Host) SetBriefing(on bool, at string) error {
	if _, err := time.Parse("15:04", at); err != nil {
		return fmt.Errorf("briefing time %q: %w", at, err)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	b := Briefing{On: on, Time: at, Last: h.st.Briefing.Last}
	now := h.cfg.Now()
	if on && !now.Before(briefingAt(now, at)) {
		b.Last = now.Format(time.DateOnly)
	}
	h.st.Briefing = b
	if err := h.saveLocked(); err != nil {
		return err
	}
	h.changedLocked()
	h.poke()
	return nil
}

// briefingAt is today's briefing time, in local time.
func briefingAt(now time.Time, at string) time.Time {
	t, _ := time.Parse("15:04", at)
	y, m, d := now.Date()
	return time.Date(y, m, d, t.Hour(), t.Minute(), 0, 0, now.Location())
}

// briefingText is what the engine is asked each morning.
const briefingText = "（每日简报）请给我今天的简报：今天到点的提醒和日程、未完成的待办（逾期的放在最前）、还在进行的事、最近记下需要跟进的事项。简短分条；没有的部分直接略过，什么都没有就说一句今天没有安排。"

// briefLocked queues today's briefing once its time came, and returns how
// long until the next check is due.
func (h *Host) briefLocked(now time.Time) time.Duration {
	b := h.st.Briefing
	if !b.On {
		return maxWait
	}
	today := now.Format(time.DateOnly)
	at := briefingAt(now, b.Time)
	if b.Last == today || now.Before(at) {
		if now.Before(at) {
			return at.Sub(now)
		}
		return maxWait
	}
	h.st.Briefing.Last = today
	h.st.Backlog = append(h.st.Backlog, Trigger{
		// Its own thread, one per day (see tidyLocked); the output still goes
		// to the conversation.
		ID: "briefing-" + today, Source: "schedule", Threads: []ThreadRef{{Source: "schedule", ID: "briefing-" + today}},
		Actor: owner, Human: true, Addressed: "direct", At: now.UTC().Format(time.RFC3339Nano),
		Text: briefingText, Channel: routed(mainChannel(), ThreadRef{Source: "schedule", ID: "briefing-" + today}), Meta: map[string]any{"briefing": today},
	})
	h.activity = now
	h.saveLocked()
	h.logf("info", "daily briefing %s queued", today)
	return maxWait
}

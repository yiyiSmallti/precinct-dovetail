package host

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// Tidying while idle. Once a day, after the person has talked to the bot
// and things have been quiet for TidyIdle, the engine is asked to tidy the
// memories (memory_tidy) and, unless turned off, to offer a skill drafted
// from something asked for the same way several times (skill_propose). Each
// tidy change is kept here for tidyKeep and can be undone from the 记忆
// page; a proposed skill is a card, and only a taken one is written to the
// skills folder. Org conversations do not count and are not read.

// TidySettings are the 记忆 page's switches and when the last tidy was.
type TidySettings struct {
	Off       bool   `json:"off,omitempty"`       // 闲时整理记忆 turned off
	SkillsOff bool   `json:"skillsOff,omitempty"` // 建议沉淀技能 turned off
	Last      string `json:"last,omitempty"`      // the date of the last tidy asked for
	Pending   bool   `json:"pending,omitempty"`   // the person talked to the bot since
}

// TidyRecord is one change of a tidy, as memory.tidied reported it.
type TidyRecord struct {
	ID     string    `json:"id"`
	At     time.Time `json:"at"`
	Kind   string    `json:"kind"` // merge | drop | add
	Label  string    `json:"label,omitempty"`
	Text   string    `json:"text,omitempty"`
	Reason string    `json:"reason,omitempty"`
	From   []Memory  `json:"from"`
	Undone bool      `json:"undone,omitempty"`
}

// Proposal is a skill the engine drafted, shown as a card.
type Proposal struct {
	Name        string    `json:"name"`
	Description string    `json:"description"`
	Body        string    `json:"body"`
	Why         string    `json:"why"`
	At          time.Time `json:"at"`
	Answered    string    `json:"answered,omitempty"`
}

// tidyKeep is how long tidy changes stay listed and can be undone.
const tidyKeep = 7 * 24 * time.Hour

// declinedKeep caps the skill names remembered as not wanted.
const declinedKeep = 50

// tidyText is what the engine is asked; skills says whether to look for
// skills, and lists the names not to offer again; learn, when not empty,
// is the learning step (learn.go); since is the day of the last tidy, from
// which what the conversation settled is read (empty: all of it).
func tidyText(memory bool, skills bool, skip []string, learn, since string) string {
	var b strings.Builder
	b.WriteString("（闲时整理）这是你在用户不在时的例行整理，用户没有在等回复，不要给用户发消息。\n")
	n := 1
	if memory {
		fmt.Fprintf(&b, "%d. 用 memory_read（limit 50）读出全部记忆，结果里有 next_offset 就带上 offset 接着读，直到没有为止；再用一次 memory_tidy 处理：重复或说同一件事的合并成一条；前后矛盾的以较新的为准合并；已经过去的一次性事项（某天要做的事、过期的安排）删掉。用户要你长期记住的偏好和事实不要删，拿不准就不动。同一次 memory_tidy 里，再把对话里定下的长期事实记下：先用 history_settled%s 读出滚动摘要「已定」里新出现的条目（结果里有 next 就带上 after 接着读，直到没有为止），其中长期有效的（约定、偏好、人和账号、计划）放进 adds，已有记忆里说过的不要重复，一次性的事不记。没有要改的就不调用。\n", n, settledSince(since))
		n++
	}
	if skills {
		fmt.Fprintf(&b, "%d. 用 orchestrator_read 看 thread/chat:main 里最近的对话。如果用户同一类事情让你做过至少两次，而且对做法有明确要求或纠正过，就用 skill_propose 起草一个技能，把用户认定的步骤和格式写进 body；最多一个，没有就不提。", n)
		if len(skip) > 0 {
			b.WriteString("这些已有或用户不要的技能不要再提：" + strings.Join(skip, "、") + "。")
		}
		b.WriteString("\n")
		n++
	}
	if learn != "" {
		fmt.Fprintf(&b, "%d. %s", n, learn)
	}
	return strings.TrimRight(b.String(), "\n")
}

// settledSince is the history_settled argument for the day of the last
// tidy: local midnight with its offset, so a checkpoint written early that
// morning east of UTC is not left out.
func settledSince(day string) string {
	t, err := time.ParseInLocation(time.DateOnly, day, time.Local)
	if err != nil {
		return ""
	}
	return "（since " + t.Format(time.RFC3339) + "）"
}

// tidyLocked queues the day's tidy once the person talked to the bot, or
// worked in a personal workspace while learning is on, and it has been
// quiet for TidyIdle; it returns how long until it may be due.
func (h *Host) tidyLocked(now time.Time) time.Duration {
	h.pruneTidyLocked(now)
	t := h.st.Tidy
	today := now.Format(time.DateOnly)
	learn, workspaces := h.learning(), h.learningWorkspaces()
	// Without a conversation with the bot, only new work in the personal
	// workspaces brings a tidy, and they are looked at once a day.
	if (t.Off && t.SkillsOff && !learn) || (!t.Pending && (!workspaces || h.st.Learn.Checked == today)) || t.Last == today {
		return maxWait
	}
	if len(h.st.Backlog) > 0 || (h.engine != nil && h.engine.busy) {
		return maxWait
	}
	if d := h.activity.Add(h.cfg.TidyIdle).Sub(now); d > 0 {
		return d
	}
	var d *learnDigest
	if workspaces {
		if h.digest == nil {
			// fetchHistory pokes the loop when it is done.
			if !h.fetching {
				h.fetching = true
				go h.fetchHistory(h.st.Learn.Cursor)
			}
			return maxWait
		}
		d, h.digest = h.digest, nil
		if d.next != "" {
			h.st.Learn.Cursor = d.next
		}
	}
	if !t.Pending && (d == nil || d.count == 0) {
		// Nothing new anywhere: no engine start for nothing. Not Last: a
		// conversation later today still brings the tidy.
		h.st.Learn.Checked = today
		h.saveLocked()
		return maxWait
	}
	step := ""
	if learn {
		step = h.learnStep(d)
	}
	var skip []string
	if !t.SkillsOff {
		for _, s := range h.skillsLocked() {
			skip = append(skip, s.Name)
		}
		for _, p := range h.st.Proposals {
			if p.Answered == "" {
				skip = append(skip, p.Name)
			}
		}
		skip = append(skip, h.st.Declined...)
	}
	h.st.Tidy.Last, h.st.Tidy.Pending = today, false
	// A background job (tidy.run), not a message to the bot: the engine
	// runs it in a Session of its own on the tool model, so the excerpts
	// stay out of the main conversation and a small model does the work.
	h.st.Removals = append(h.st.Removals, Removal{Kind: "tidy", ID: "tidy-" + today, Text: tidyText(!t.Off, !t.SkillsOff, skip, step, t.Last)})
	h.activity = now
	h.saveLocked()
	h.logf("info", "tidy %s queued", today)
	return maxWait
}

func (h *Host) pruneTidyLocked(now time.Time) {
	keep := h.st.TidyLog[:0]
	for _, r := range h.st.TidyLog {
		if now.Sub(r.At) < tidyKeep {
			keep = append(keep, r)
		}
	}
	changed := len(keep) != len(h.st.TidyLog)
	h.st.TidyLog = keep
	for id, p := range h.st.Proposals {
		if p.Answered != "" && now.Sub(p.At) >= tidyKeep {
			delete(h.st.Proposals, id)
			changed = true
		}
	}
	if h.pruneLearnLocked(now) {
		changed = true
	}
	if changed {
		h.saveLocked()
		h.changedLocked()
	}
}

// tidiedLocked records a memory.tidied, newest first.
func (h *Host) tidiedLocked(raw json.RawMessage) {
	var q struct {
		Items []TidyRecord `json:"items"`
	}
	if json.Unmarshal(raw, &q) != nil {
		return
	}
	now := h.cfg.Now()
	var add []TidyRecord
	for _, it := range q.Items {
		if it.ID == "" || (it.Kind != "merge" && it.Kind != "drop" && it.Kind != "add") {
			continue
		}
		it.At, it.Undone = now, false
		add = append(add, it)
	}
	h.st.TidyLog = append(add, h.st.TidyLog...)
	h.saveLocked()
	h.changedLocked()
}

// SetTidy sets the 记忆 page's switches.
func (h *Host) SetTidy(memory, skills bool) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	prev := h.st.Tidy
	h.st.Tidy.Off, h.st.Tidy.SkillsOff = !memory, !skills
	if err := h.saveLocked(); err != nil {
		h.st.Tidy = prev
		return err
	}
	h.changedLocked()
	return nil
}

// UndoTidy undoes one tidy change: the engine is told with memory.untidy.
func (h *Host) UndoTidy(id string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	for i := range h.st.TidyLog {
		r := &h.st.TidyLog[i]
		if r.ID != id {
			continue
		}
		if r.Undone {
			return nil
		}
		r.Undone = true
		h.st.Removals = append(h.st.Removals, Removal{Kind: "untidy", ID: id})
		if err := h.saveLocked(); err != nil {
			r.Undone = false
			h.st.Removals = h.st.Removals[:len(h.st.Removals)-1]
			return err
		}
		h.changedLocked()
		h.poke()
		return nil
	}
	return fmt.Errorf("no tidy change %q", id)
}

// proposedLocked shows a skill.proposed as a card, unless the person said
// no to that name before or has such a skill.
func (h *Host) proposedLocked(raw json.RawMessage) {
	var p Proposal
	if json.Unmarshal(raw, &p) != nil || !skillName.MatchString(p.Name) || strings.TrimSpace(p.Body) == "" || strings.TrimSpace(p.Description) == "" {
		return
	}
	if h.st.Tidy.SkillsOff {
		return
	}
	for _, n := range h.st.Declined {
		if n == p.Name {
			return
		}
	}
	for _, s := range h.skillsLocked() {
		if s.Name == p.Name {
			return
		}
	}
	for _, q := range h.st.Proposals {
		if q.Name == p.Name && q.Answered == "" {
			return
		}
	}
	p.At, p.Answered = h.cfg.Now(), ""
	id := "skill-" + newID()
	if h.st.Proposals == nil {
		h.st.Proposals = map[string]*Proposal{}
	}
	h.st.Proposals[id] = &p
	h.saveLocked()
	h.changedLocked()
	it := proposalItem(id, &p)
	go func() {
		if err := h.cfg.Post(h.ctx, it); err != nil {
			h.logf("warn", "showing skill proposal %s: %v", id, err)
		}
	}()
}

func proposalItem(id string, p *Proposal) Item {
	text := fmt.Sprintf("我注意到%s，想把做法记成技能「%s」，以后照着做：\n\n**什么时候用**：%s\n\n**怎么做**：\n%s", strings.TrimSuffix(p.Why, "。"), p.Name, p.Description, clipRunes(p.Body, 600))
	it := Item{ID: id, Title: "💡 技能建议", Text: text, TS: p.At}
	if p.Answered != "" {
		it.Text += "\n\n" + p.Answered
		return it
	}
	it.Actions = []Button{{ID: "take", Label: "收下", Style: "primary"}, {ID: "decline", Label: "不要"}}
	return it
}

func clipRunes(s string, n int) string {
	r := []rune(strings.TrimSpace(s))
	if len(r) <= n {
		return string(r)
	}
	return string(r[:n]) + "……（全文在「技能」页）"
}

// Repost shows an updated card, such as a proposal answered on a page.
func (h *Host) Repost(it Item) {
	go func() {
		if err := h.cfg.Post(h.ctx, it); err != nil {
			h.logf("warn", "updating card %s: %v", it.ID, err)
		}
	}()
}

// AnswerProposal takes or declines a proposed skill, from its card or the
// 技能 page.
func (h *Host) AnswerProposal(id, action string) (Item, error) {
	h.mu.Lock()
	p := h.st.Proposals[id]
	if p == nil {
		h.mu.Unlock()
		return Item{}, fmt.Errorf("no skill proposal %q", id)
	}
	if p.Answered != "" {
		it := proposalItem(id, p)
		h.mu.Unlock()
		return it, nil
	}
	h.mu.Unlock()
	switch action {
	case "take":
		if err := h.CreateSkill(p.Name, p.Description, p.Body); err != nil {
			return Item{}, err
		}
	case "decline":
	default:
		return Item{}, fmt.Errorf("skill proposal has no action %q", action)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if action == "take" {
		p.Answered = "✅ 已收下，在「技能」页可以查看或删除"
		if h.learning() {
			h.shareSkillLocked(p.Name, p.Description, p.Body)
		}
	} else {
		p.Answered = "已忽略，以后不再建议这个"
		h.st.Declined = append(h.st.Declined, p.Name)
		if n := len(h.st.Declined); n > declinedKeep {
			h.st.Declined = h.st.Declined[n-declinedKeep:]
		}
	}
	if err := h.saveLocked(); err != nil {
		return Item{}, err
	}
	h.changedLocked()
	return proposalItem(id, p), nil
}

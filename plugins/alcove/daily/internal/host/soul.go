package host

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

// The bot speaks as Alcove's SOUL (Charter ADR 0010 decision 3, ADR 0006
// section 4): the personal bot as the person's SOUL, the org bot as the
// default SOUL with the person's name only. The engine gets the SOUL's text
// and the baseline after it as persona, in host.hello and with persona.set
// when it changes; the main Session's prompt ends with it from the next turn
// on. The SOUL is read from Alcove (personal.get) every soulPoll.
//
// The bot used to keep a persona of its own: bot/SOUL.md and the 人设与风格
// page's fields. migrateSoul moves what the person wrote there into
// Alcove's SOUL once, on the first start of this version (ADR 0010 design
// section 1).

// Identity is a SOUL as Alcove resolved it: Text starts the persona and
// Baseline follows it; Raw is the file as written and Custom whether the
// person rewrote the default.
type Identity struct {
	Name, Text, Baseline, Raw string
	Custom                    bool
}

// SoulSource reads the SOUL the bot speaks as.
type SoulSource interface {
	Soul(ctx context.Context) (Identity, error)
}

// SoulWriter changes the person's SOUL (personal_context): the migration
// and the speaking habits the person took from a card.
type SoulWriter interface {
	SetSoul(ctx context.Context, text string) error
	AppendSoulHabit(ctx context.Context, line string) error
}

const soulPoll = 2 * time.Second

// identityWait is how long host.hello waits for the first read of the SOUL.
const identityWait = 15 * time.Second

// soulHabits is the heading of Alcove's SOUL that learned habits go under.
const soulHabits = "## 学到的说话习惯"

// soulChoiceID is the card asking which of two rewritten SOULs to keep.
const soulChoiceID = "soul-choice"

// FromDailyFile is where the SOUL not chosen is kept, in Alcove's personal
// folder.
const FromDailyFile = "SOUL.from-daily.md"

// soulChoice is the pending (or answered) choice between Alcove's SOUL and
// the one made from the bot's old persona.
type soulChoice struct {
	Alcove   string `json:"alcove"` // Alcove's SOUL.md when asked
	Daily    string `json:"daily"`  // the bot's old persona as a SOUL.md
	Answered string `json:"answered,omitempty"`
}

func (h *Host) soulPath() string { return filepath.Join(h.cfg.BotDir, "SOUL.md") }

// personaTextLocked is the persona the engine reads: the SOUL, then the
// baseline.
func (h *Host) personaTextLocked() string {
	if h.cfg.FixedPersona {
		return h.fixedPersona
	}
	t := strings.TrimSpace(h.identity.Text)
	if b := strings.TrimSpace(h.identity.Baseline); b != "" {
		if t != "" {
			t += "\n\n"
		}
		t += b
	}
	return t
}

// identityLoaded lets host.hello go on: the SOUL was read, or there is
// none to read.
func (h *Host) identityLoaded() { h.identityOnce.Do(func() { close(h.identityReady) }) }

// IdentityReady is closed once the SOUL was first read (after the old
// persona moved, for the personal bot).
func (h *Host) IdentityReady() <-chan struct{} { return h.identityReady }

// waitIdentity holds host.hello until the SOUL was first read, so the first
// turn already speaks as it.
func (h *Host) waitIdentity() {
	select {
	case <-h.identityReady:
	case <-time.After(identityWait):
	case <-h.ctx.Done():
	}
}

// watchSoul migrates the old persona, then follows Alcove's SOUL.
func (h *Host) watchSoul() {
	if h.cfg.Soul == nil {
		h.identityLoaded()
		return
	}
	if h.cfg.SoulAfter != nil {
		// The org bot takes the personal SOUL's name: let its migration
		// land first, so the first org turn already has the moved name.
		select {
		case <-h.cfg.SoulAfter:
		case <-time.After(identityWait):
		case <-h.ctx.Done():
			return
		}
	}
	t := time.NewTicker(soulPoll)
	defer t.Stop()
	migrated := false
	for {
		if !migrated {
			migrated = h.migrateSoul()
		}
		if read := h.refreshIdentity(); migrated && read {
			h.identityLoaded()
		}
		select {
		case <-h.ctx.Done():
			return
		case <-t.C:
		}
	}
}

// refreshIdentity reads the SOUL, true when it could; an attached engine
// gets a changed persona with persona.set.
func (h *Host) refreshIdentity() bool {
	ctx, cancel := context.WithTimeout(h.ctx, 10*time.Second)
	id, err := h.cfg.Soul.Soul(ctx)
	cancel()
	h.mu.Lock()
	defer h.mu.Unlock()
	if err != nil {
		if msg := err.Error(); msg != h.identityErr {
			h.identityErr = msg
			h.logf("warn", "reading the SOUL: %v", err)
		}
		return false
	}
	h.identityErr = ""
	if id == h.identity {
		return true
	}
	before := h.personaTextLocked()
	h.identity = id
	if h.personaTextLocked() != before {
		if h.engine != nil {
			h.st.PersonaPending = true
			h.saveLocked()
		}
		h.poke()
	}
	h.changedLocked()
	return true
}

// migrateSoul moves the bot's old persona into Alcove's SOUL, once; true
// when there is nothing (more) to do now. Only the personal bot has one to
// move: the org bot uses the default SOUL with the person's name.
//
//   - bot/SOUL.md is the old default or a preset and the page's fields are
//     empty: nothing moves (learned speaking habits, if any, are added to
//     the SOUL's 学到的说话习惯).
//   - the person wrote either, Alcove's SOUL is still the default: the old
//     persona becomes the SOUL (the page's name its name, the page's other
//     fields lines at the end of 说话方式, the learned habits under
//     学到的说话习惯).
//   - both were rewritten: a card asks which to keep (answerSoulChoice).
//
// Afterwards the page's fields are cleared and bot/SOUL.md is renamed
// SOUL.md.migrated.
func (h *Host) migrateSoul() bool {
	h.mu.Lock()
	if h.cfg.SoulWriter == nil || h.st.SoulMigrated || h.st.SoulChoice != nil {
		h.mu.Unlock()
		return true
	}
	persona := h.st.Persona
	h.mu.Unlock()
	file, problem := readSoul(h.soulPath())
	if problem != "" {
		// Not moved, and not set aside: a file that could not be read is
		// not one the person left empty. Tried again on every poll.
		h.migrateWarn("reading the old SOUL.md to move it: %s", problem)
		return false
	}
	body, habits := file, []string(nil)
	if start, end, ok := learnedSection(file); ok {
		for _, l := range strings.Split(file[start+len(soulLearned):end], "\n") {
			if l = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(l), "-")); l != "" {
				habits = append(habits, l)
			}
		}
		body = strings.TrimSpace(file[:start] + file[end:])
	}
	soulOwn := body != "" && !isPreset(body)
	style := Persona{Call: persona.Call, Tone: persona.Tone, Length: persona.Length, Emoji: persona.Emoji, Extra: persona.Extra}
	pageOwn := style != (Persona{}) || persona.Name != "" && !isPresetName(persona.Name)
	ctx, cancel := context.WithTimeout(h.ctx, 30*time.Second)
	defer cancel()
	cur, err := h.cfg.Soul.Soul(ctx)
	if err != nil {
		h.migrateWarn("moving the old persona: reading the SOUL: %v", err)
		return false
	}
	if !soulOwn && !pageOwn {
		// One line at a time, counted, so a retry (or a restart) goes on
		// where the last one stopped instead of adding lines twice.
		h.mu.Lock()
		done := h.st.SoulHabitsMoved
		h.mu.Unlock()
		for i := done; i < len(habits); i++ {
			if err := h.cfg.SoulWriter.AppendSoulHabit(ctx, habits[i]); err != nil {
				h.migrateWarn("moving a learned habit into the SOUL: %v", err)
				return false
			}
			h.mu.Lock()
			h.st.SoulHabitsMoved = i + 1
			h.saveLocked()
			h.mu.Unlock()
		}
		h.finishMigration("nothing of the person's in the old persona")
		return true
	}
	base := cur.Raw
	if soulOwn {
		base = body
	}
	daily := composeSoul(base, persona.Name, style.Text(), habits)
	h.mu.Lock()
	written := h.st.SoulMigrating
	h.mu.Unlock()
	if strings.TrimSpace(cur.Raw) == strings.TrimSpace(daily) || written != "" && strings.TrimSpace(cur.Raw) == strings.TrimSpace(written) {
		// Written already (stopped before it was noted down), or the same.
		// SoulMigrating is what was written: made from the SOUL as it was
		// then, so it cannot be made again from the SOUL as it is now.
		h.finishMigration("the SOUL already is the old persona")
		return true
	}
	if !cur.Custom {
		h.mu.Lock()
		h.st.SoulMigrating = daily
		err := h.saveLocked()
		h.mu.Unlock()
		if err != nil {
			h.migrateWarn("moving the old persona: noting it down: %v", err)
			return false
		}
		if err := h.cfg.SoulWriter.SetSoul(ctx, daily); err != nil {
			h.migrateWarn("moving the old persona into the SOUL: %v", err)
			return false
		}
		h.finishMigration("the old persona is now the SOUL")
		return true
	}
	h.mu.Lock()
	h.st.SoulChoice = &soulChoice{Alcove: cur.Raw, Daily: daily}
	err = h.saveLocked()
	it := soulChoiceItem(h.st.SoulChoice, h.cfg.PersonalDir)
	h.mu.Unlock()
	if err != nil {
		return false
	}
	h.logf("info", "both SOULs were rewritten: asking which to keep")
	h.Repost(it)
	return true
}

// migrateWarn logs a migration problem once, not on every retry.
func (h *Host) migrateWarn(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	h.mu.Lock()
	same := msg == h.migrateErr
	h.migrateErr = msg
	h.mu.Unlock()
	if !same {
		h.logf("warn", "%s", msg)
	}
}

// finishMigration clears the page's fields and sets bot/SOUL.md aside.
func (h *Host) finishMigration(how string) {
	if err := os.Rename(h.soulPath(), h.soulPath()+".migrated"); err != nil && !errors.Is(err, fs.ErrNotExist) {
		h.logf("warn", "setting the old SOUL.md aside: %v", err)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.st.Persona, h.st.SoulMigrated, h.st.SoulMigrating = Persona{}, true, ""
	h.saveLocked()
	h.logf("info", "moved the old persona into Alcove's SOUL: %s", how)
}

// answerSoulChoice keeps the SOUL the person picked ("alcove" or "daily")
// and files the other as FromDailyFile.
func (h *Host) answerSoulChoice(action string) (Item, error) {
	if action != "alcove" && action != "daily" {
		return Item{}, fmt.Errorf("card %q has no action %q", soulChoiceID, action)
	}
	h.mu.Lock()
	c := h.st.SoulChoice
	if c == nil {
		h.mu.Unlock()
		return Item{}, fmt.Errorf("no card %q", soulChoiceID)
	}
	if c.Answered != "" || h.soulAnswering {
		// Answered, or a first click is still being applied.
		it := soulChoiceItem(c, h.cfg.PersonalDir)
		h.mu.Unlock()
		return it, nil
	}
	h.soulAnswering = true
	choice := *c
	h.mu.Unlock()
	defer func() {
		h.mu.Lock()
		h.soulAnswering = false
		h.mu.Unlock()
	}()
	if h.cfg.PersonalDir == "" {
		return Item{}, errors.New("不知道 Alcove 的个人目录在哪")
	}
	ctx, cancel := context.WithTimeout(h.ctx, 30*time.Second)
	defer cancel()
	keep, other := "", choice.Daily
	if action == "daily" {
		// File Alcove's SOUL as it is now: it may have been edited while
		// the card waited.
		cur, err := h.cfg.Soul.Soul(ctx)
		if err != nil {
			return Item{}, err
		}
		if strings.TrimSpace(cur.Raw) == strings.TrimSpace(choice.Daily) {
			// A retry after the pick was applied (the answer to SetSoul was
			// lost): the backup was written before it, keep that one.
			h.finishMigration("the person kept the daily one")
			h.mu.Lock()
			defer h.mu.Unlock()
			h.st.SoulChoice.Answered = action
			h.saveLocked()
			h.changedLocked()
			return soulChoiceItem(h.st.SoulChoice, h.cfg.PersonalDir), nil
		}
		keep, other = choice.Daily, cur.Raw
	}
	if err := writeSoul(filepath.Join(h.cfg.PersonalDir, FromDailyFile), other); err != nil {
		return Item{}, err
	}
	if keep != "" {
		if err := h.cfg.SoulWriter.SetSoul(ctx, keep); err != nil {
			return Item{}, err
		}
	}
	h.finishMigration("the person kept the " + action + " one")
	h.mu.Lock()
	defer h.mu.Unlock()
	h.st.SoulChoice.Answered = action
	h.saveLocked()
	h.changedLocked()
	return soulChoiceItem(h.st.SoulChoice, h.cfg.PersonalDir), nil
}

// soulChoiceItem is the card: the start of each SOUL side by side.
func soulChoiceItem(c *soulChoice, dir string) Item {
	file := filepath.Join(dir, FromDailyFile)
	text := "设置里的 SOUL 和助手原来的人设（人设与风格页、bot/SOUL.md）你都改过，不自动合并。选一份接着用，另一份存到 " + file + " 备查，之后都在设置 › SOUL 里改。\n\n" +
		"【设置里的 SOUL】\n" + soulHead(c.Alcove) + "\n\n【原来的人设】\n" + soulHead(c.Daily)
	it := Item{ID: soulChoiceID, Title: "用哪一份人设？", Text: text}
	switch c.Answered {
	case "":
		it.Actions = []Button{{ID: "alcove", Label: "用设置里的 SOUL", Style: "primary"}, {ID: "daily", Label: "用原来的人设"}}
	case "alcove":
		it.Text += "\n\n✅ 用了设置里的 SOUL，原来的人设存在 " + file
	default:
		it.Text += "\n\n✅ 用了原来的人设，之前设置里的 SOUL 存在 " + file
	}
	return it
}

var commentRe = regexp.MustCompile(`(?s)<!--.*?-->`)

// soulHead is the start of a SOUL.md as the card shows it: no frontmatter
// but the name, no comments, at most soulHeadRunes.
func soulHead(raw string) string {
	const soulHeadRunes = 240
	name, body := "", raw
	if rest, ok := strings.CutPrefix(raw, "---\n"); ok {
		if end := strings.Index(rest, "\n---"); end >= 0 {
			for _, l := range strings.Split(rest[:end], "\n") {
				if k, v, ok := strings.Cut(l, ":"); ok && strings.TrimSpace(k) == "name" {
					name = strings.Trim(strings.TrimSpace(v), `"'`)
				}
			}
			body = rest[end+4:]
		}
	}
	body = strings.TrimSpace(commentRe.ReplaceAllString(body, ""))
	if r := []rune(body); len(r) > soulHeadRunes {
		body = string(r[:soulHeadRunes]) + "…"
	}
	if name != "" {
		body = "名字：" + name + "\n" + body
	}
	return body
}

// composeSoul is the old persona as a SOUL.md: base with name in its
// frontmatter, the page's other fields at the end of 说话方式, the learned
// habits under 学到的说话习惯.
func composeSoul(base, name, style string, habits []string) string {
	text := strings.TrimSpace(base)
	if name != "" {
		text = withName(text, name)
	}
	if style != "" {
		text = addToSection(text, "## 说话方式", style)
	}
	if len(habits) > 0 {
		text = addToSection(text, soulHabits, "- "+strings.Join(habits, "\n- "))
	}
	return text
}

// addToSection adds lines at the end of the section under heading, which is
// added at the end when there is none.
func addToSection(text, heading, lines string) string {
	i := strings.Index(text, "\n"+heading+"\n")
	if i < 0 && !strings.HasPrefix(text, heading+"\n") {
		return strings.TrimRight(text, "\n") + "\n\n" + heading + "\n\n" + lines
	}
	start := i + 1 + len(heading)
	if i < 0 {
		start = len(heading)
	}
	end := len(text)
	if j := strings.Index(text[start:], "\n#"); j >= 0 {
		end = start + j
	}
	rest := text[end:]
	if rest != "" {
		rest = "\n" + rest
	}
	return strings.TrimRight(text[:end], "\n") + "\n" + lines + rest
}

// withName sets the frontmatter name of a SOUL.md, adding a frontmatter
// when there is none.
func withName(raw, name string) string {
	line := "name: " + name
	if rest, ok := strings.CutPrefix(raw, "---\n"); ok {
		if end := strings.Index(rest, "\n---"); end >= 0 {
			fm := strings.Split(rest[:end], "\n")
			found := false
			for i, l := range fm {
				if k, _, ok := strings.Cut(strings.TrimSpace(l), ":"); ok && strings.TrimSpace(k) == "name" {
					fm[i], found = line, true
				}
			}
			if !found {
				fm = append(fm, line)
			}
			return "---\n" + strings.Join(fm, "\n") + rest[end:]
		}
	}
	return "---\n" + line + "\n---\n\n" + raw
}

// readSoul reads the old bot/SOUL.md; "" with no problem when there is none.
func readSoul(path string) (text, problem string) {
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return "", ""
	}
	if err != nil {
		return "", err.Error()
	}
	if !utf8.Valid(b) {
		return "", "SOUL.md 不是 UTF-8 文本"
	}
	return strings.TrimSpace(strings.ReplaceAll(string(b), "\r\n", "\n")), ""
}

func writeSoul(path, text string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp := path + ".saving"
	if err := os.WriteFile(tmp, []byte(strings.TrimSpace(text)+"\n"), 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

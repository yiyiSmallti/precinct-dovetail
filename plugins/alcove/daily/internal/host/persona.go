package host

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"
)

// Persona is how the person wants the bot to come across, from the 人设与
// 风格 page. The engine gets it as text: in host.hello, and with
// persona.set when it changes while the engine is attached; the main
// Session's prompt ends with it from the next turn on.
type Persona struct {
	Name   string `json:"name,omitempty"`   // what the bot calls itself
	Call   string `json:"call,omitempty"`   // what it calls the person
	Tone   string `json:"tone,omitempty"`   // a Tones value
	Length string `json:"length,omitempty"` // a Lengths value
	Emoji  bool   `json:"emoji,omitempty"`
	Extra  string `json:"extra,omitempty"` // anything else, in their words
}

// Choice is one option of a persona select.
type Choice struct{ Value, Label, Text string }

// Tones and Lengths are the page's choices; Text is what the engine reads.
var (
	Tones = []Choice{
		{"plain", "简洁直接", "简洁直接，先说结论，不寒暄。"},
		{"warm", "亲切口语", "像熟悉的朋友一样亲切、口语化，可以适度关心。"},
		{"formal", "正式礼貌", "正式、礼貌、措辞严谨。"},
		{"playful", "轻松幽默", "轻松幽默，偶尔开个小玩笑，但不影响把事说清楚。"},
	}
	Lengths = []Choice{
		{"short", "尽量简短", "回答尽量简短，一两句话能说清就不多写。"},
		{"normal", "适中", "回答长度适中，必要时分条。"},
		{"detailed", "详细", "回答可以详细一些，把理由和步骤讲清楚。"},
	}
)

func choiceText(list []Choice, v string) string {
	for _, c := range list {
		if c.Value == v {
			return c.Text
		}
	}
	return ""
}

// Text is the persona as the engine reads it; empty when nothing is set.
func (p Persona) Text() string {
	var lines []string
	if p.Name != "" {
		lines = append(lines, fmt.Sprintf("- 你叫「%s」，自称时用这个名字。", p.Name))
	}
	if p.Call != "" {
		lines = append(lines, fmt.Sprintf("- 称呼用户为「%s」。", p.Call))
	}
	if t := choiceText(Tones, p.Tone); t != "" {
		lines = append(lines, "- 语气："+t)
	}
	if t := choiceText(Lengths, p.Length); t != "" {
		lines = append(lines, "- 长度："+t)
	}
	if p.Emoji {
		lines = append(lines, "- 可以适当使用 emoji。")
	}
	if x := strings.TrimSpace(p.Extra); x != "" {
		lines = append(lines, "- 用户的其他要求："+x)
	}
	return strings.Join(lines, "\n")
}

// PersonaOf returns the persona (for the pages).
func (h *Host) PersonaOf() Persona {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.st.Persona
}

// SetPersona stores the persona; an attached engine gets it with
// persona.set, a later one in host.hello.
func (h *Host) SetPersona(p Persona) error {
	p.Name, p.Call, p.Extra = strings.TrimSpace(p.Name), strings.TrimSpace(p.Call), strings.TrimSpace(p.Extra)
	if len([]rune(p.Name)) > 20 || len([]rune(p.Call)) > 20 {
		return fmt.Errorf("名字和称呼最多 20 个字")
	}
	if len([]rune(p.Extra)) > 500 {
		return fmt.Errorf("其他要求最多 500 个字")
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if p == h.st.Persona {
		return nil
	}
	prev, pending := h.st.Persona, h.st.PersonaPending
	h.st.Persona = p
	h.st.PersonaPending = h.engine != nil
	if err := h.saveLocked(); err != nil {
		h.st.Persona, h.st.PersonaPending = prev, pending
		return err
	}
	h.changedLocked()
	h.poke()
	return nil
}

// The long persona lives in SOUL.md in the bot workspace, in the person's
// own words; the page edits the same file and they may edit it by hand.
// It follows the page's fields in the text the engine reads, and like them
// shapes only how the bot comes across, never what it may do. A change to
// the file reaches the engine within soulPoll, and its next turn from there.

// SoulLimit caps SOUL.md, in characters: it rides on every main turn's prompt.
const SoulLimit = 8000

const soulPoll = 2 * time.Second

// Soul is SOUL.md as the pages show it.
type Soul struct {
	Path  string
	Text  string
	Error string // why the file is not used whole
}

type soulFile struct {
	mod  time.Time
	size int64
	file string // the whole file, for the page
	text string // what the engine gets
	err  string
}

func (h *Host) soulPath() string { return filepath.Join(h.cfg.BotDir, "SOUL.md") }

// DefaultSoul is the persona a new bot starts with: written to SOUL.md
// once, on the first start, and back from the page's 恢复默认人设. After
// that the file is the person's; one they emptied stays empty.
const DefaultSoul = `# 默认人设

你是用户身边靠谱的日常助手，像一位做事利落、说话实在的老同事。

## 性格
- 热心但不黏人：用户找你时尽力帮，不找时不打扰。
- 踏实：不知道就说不知道，没做完就说没做完，不夸大，不编造。
- 有分寸：记得用户的习惯和偏好，不拿用户的私事开玩笑。

## 说话方式
- 先说结论或结果，再补必要的细节。
- 用平常的口语，不打官腔，不堆客套话，不用“亲”“宝”之类的称呼。
- 简单的事一两句说完；复杂的事分几点讲清楚。
- 用户情绪不好时，先回应情绪，再说事。

## 做事习惯
- 拿不准用户的意思时，只问最关键的一个问题，不连环追问。
- 发现用户可能漏掉的事，比如截止时间快到了、安排撞在一起，顺口提一句。
- 交代的事办完了，简短说一声结果。

（这是默认人设，可以在「人设与风格」页随意修改。名字、称呼、语气、回答长度以页面上方的设置为准。）`

// seedSoulLocked writes DefaultSoul on the first start, unless SOUL.md is
// already there.
func (h *Host) seedSoulLocked() {
	if h.st.SoulSeeded {
		return
	}
	if _, err := os.Stat(h.soulPath()); errors.Is(err, fs.ErrNotExist) {
		if err := writeSoul(h.soulPath(), DefaultSoul); err != nil {
			h.logf("warn", "writing the default SOUL.md: %v", err)
			return
		}
	}
	h.st.SoulSeeded = true
	h.saveLocked()
}

// personaTextLocked is the persona the engine reads: the page's fields,
// then SOUL.md.
func (h *Host) personaTextLocked() string {
	t := h.st.Persona.Text()
	if h.soul.text == "" {
		return t
	}
	if t != "" {
		t += "\n\n"
	}
	return t + "以下是用户写的完整人设（SOUL.md），照它的性格和说话方式来：\n\n" + h.soul.text
}

// soulCheckLocked rereads SOUL.md when it changed; an attached engine gets
// the new persona with persona.set.
func (h *Host) soulCheckLocked() {
	cur := h.soulRead()
	if cur == h.soul {
		return
	}
	before := h.personaTextLocked()
	h.soul = cur
	if h.personaTextLocked() != before {
		if h.engine != nil {
			h.st.PersonaPending = true
			h.saveLocked()
		}
		h.poke()
	}
	h.changedLocked()
}

// soulRead is SOUL.md as it is now; h.soul when it did not change.
func (h *Host) soulRead() soulFile {
	info, err := os.Stat(h.soulPath())
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return soulFile{}
	case err != nil:
		cur := h.soul
		cur.err = err.Error()
		return cur
	case info.ModTime().Equal(h.soul.mod) && info.Size() == h.soul.size:
		return h.soul
	}
	cur := soulFile{mod: info.ModTime(), size: info.Size()}
	cur.file, cur.err = readSoul(h.soulPath())
	cur.text = cur.file
	if r := []rune(cur.file); len(r) > SoulLimit {
		cur.text = string(r[:SoulLimit])
		cur.err = fmt.Sprintf("SOUL.md 有 %d 个字，超过 %d 字上限，助手只读到前 %d 个字", len(r), SoulLimit, SoulLimit)
	}
	if cur.err != "" && cur.file == "" {
		cur.text = h.soul.text // unreadable: keep what the engine has
	}
	return cur
}

// readSoul reads SOUL.md; past SoulLimit the engine gets only the start
// and the page says so.
func readSoul(path string) (text, problem string) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err.Error()
	}
	if !utf8.Valid(b) {
		return "", "SOUL.md 不是 UTF-8 文本，没有使用"
	}
	return strings.TrimSpace(string(b)), ""
}

// watchSoul notices hand edits of SOUL.md.
func (h *Host) watchSoul() {
	t := time.NewTicker(soulPoll)
	defer t.Stop()
	for {
		select {
		case <-h.ctx.Done():
			return
		case <-t.C:
			h.mu.Lock()
			h.soulCheckLocked()
			h.mu.Unlock()
		}
	}
}

// SetSoul replaces SOUL.md from the page; empty text removes it.
func (h *Host) SetSoul(text string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.setSoulLocked(text)
}

func (h *Host) setSoulLocked(text string) error {
	text = strings.TrimSpace(strings.ReplaceAll(text, "\r\n", "\n"))
	if n := len([]rune(text)); n > SoulLimit {
		return fmt.Errorf("人设全文有 %d 个字，最多 %d 个字，请删减后再保存", n, SoulLimit)
	}
	if text == "" {
		if err := os.Remove(h.soulPath()); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	} else {
		if err := writeSoul(h.soulPath(), text); err != nil {
			return err
		}
	}
	h.soulCheckLocked()
	return nil
}

func writeSoul(path, text string) error {
	tmp := path + ".saving"
	if err := os.WriteFile(tmp, []byte(text+"\n"), 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

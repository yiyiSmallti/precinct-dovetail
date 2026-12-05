package host

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"
)

// Property tests generalising fixed bugs; see docs/property-tests.md for the
// inventory (fix ids in brackets).

// yamlScalar reads one YAML flow scalar the way a YAML 1.2 loader does, for
// the two forms a front matter value may take here: a double-quoted string
// (with YAML's own escapes) or a plain scalar. ok is false when a loader
// would not read the line as that one string value (a plain scalar holding
// ": " or " #", or starting with an indicator; a bad escape).
func yamlScalar(v string) (string, bool) {
	if strings.HasPrefix(v, `"`) {
		if len(v) < 2 || !strings.HasSuffix(v, `"`) {
			return "", false
		}
		in := []rune(v[1 : len(v)-1])
		var b strings.Builder
		simple := map[rune]string{'0': "\x00", 'a': "\a", 'b': "\b", 't': "\t", '\t': "\t", 'n': "\n", 'v': "\v", 'f': "\f", 'r': "\r", 'e': "\x1b",
			' ': " ", '"': `"`, '/': "/", '\\': `\`, 'N': "\u0085", '_': " ", 'L': " ", 'P': " "}
		for i := 0; i < len(in); i++ {
			r := in[i]
			if r == '"' {
				return "", false
			}
			if r != '\\' {
				b.WriteRune(r)
				continue
			}
			i++
			if i >= len(in) {
				return "", false
			}
			if s, ok := simple[in[i]]; ok {
				b.WriteString(s)
				continue
			}
			n := map[rune]int{'x': 2, 'u': 4, 'U': 8}[in[i]]
			if n == 0 || i+n >= len(in) {
				return "", false
			}
			code, err := strconv.ParseUint(string(in[i+1:i+1+n]), 16, 32)
			if err != nil {
				return "", false
			}
			b.WriteRune(rune(code))
			i += n
		}
		return b.String(), true
	}
	if v == "" || strings.ContainsAny(v[:1], "#&*!|>'\"%@`[]{},") || strings.Contains(v, ": ") || strings.Contains(v, " #") ||
		strings.HasSuffix(v, ":") || strings.HasPrefix(v, "- ") || strings.HasPrefix(v, "? ") || strings.HasPrefix(v, ": ") {
		return "", false
	}
	return v, true
}

// [B18] Whatever a skill's description holds (": ", a leading "#", quotes,
// backslashes, any Unicode), the SKILL.md CreateSkill writes has a
// description a YAML loader reads back as exactly that text, and the host's
// own reader agrees.
func TestProp_SkillDescriptionRoundTrip(t *testing.T) {
	h := newTestHost(t, func(Item) error { return nil })
	n := 0
	piece := rapid.OneOf(
		rapid.SampledFrom([]string{": ", "#", " #", `"`, "'", `\`, `\n`, "- ", "? ", "{", "[", ",", "&", "*", "!", "|", ">", "%", "@", "`", ":", " ", "\x7f", "é", "整理", "\U0001F600"}),
		rapid.StringMatching(`[a-zA-Z0-9 ]{1,6}`),
		rapid.String(),
	)
	rapid.Check(t, func(t *rapid.T) {
		n++
		parts := rapid.SliceOfN(piece, 1, 6).Draw(t, "desc")
		desc := strings.Join(parts, "")
		want := strings.Join(strings.Fields(desc), " ") // as CreateSkill normalises it
		if want == "" {
			return
		}
		name := fmt.Sprintf("skill-%d", n)
		if err := h.CreateSkill(name, desc, "do it"); err != nil {
			t.Fatalf("CreateSkill(%q): %v", desc, err)
		}
		file := filepath.Join(h.skillsDir(), name, "SKILL.md")
		f, err := os.Open(file)
		if err != nil {
			t.Fatal(err)
		}
		var line string
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			if v, ok := strings.CutPrefix(sc.Text(), "description:"); ok {
				line = strings.TrimSpace(v)
				break
			}
		}
		f.Close()
		got, ok := yamlScalar(line)
		if !ok || got != want {
			t.Fatalf("description %q written as %s: a YAML loader reads %q (ok=%v)", want, line, got, ok)
		}
		_, own, err := skillHead(file)
		if err != nil || own != want {
			t.Fatalf("description %q read back by the host as %q (%v)", want, own, err)
		}
	})
}

// [B19] However Alcove's input deliveries, resends and disk failures
// interleave, an input is acknowledged only once it is on disk; then it is
// stored exactly once (a resend of an acknowledged id adds nothing), and a
// failed one is taken again on its resend.
func TestProp_InputAckedOnlyOnceStored(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		h := newPropHost(t)
		defer h.Close()
		blocker := filepath.Join(h.cfg.BotDir, StateFile+".tmp")
		var acked []string
		ackedSet := map[string]bool{}
		for i, steps := 0, rapid.IntRange(1, 12).Draw(t, "steps"); i < steps; i++ {
			id := fmt.Sprintf("in-%d", rapid.IntRange(0, 3).Draw(t, "id"))
			diskFails := rapid.IntRange(0, 2).Draw(t, "diskFails") == 0
			if diskFails {
				os.Mkdir(blocker, 0o700)
			}
			err := h.Input(id, "hi "+id, time.Now())
			os.Remove(blocker)
			switch {
			case ackedSet[id] && err != nil:
				t.Fatalf("resend of acknowledged %s refused: %v", id, err)
			case !ackedSet[id] && diskFails && err == nil:
				t.Fatalf("%s acknowledged although it could not be stored", id)
			case !ackedSet[id] && !diskFails && err != nil:
				t.Fatalf("%s refused with a working disk: %v", id, err)
			}
			if err == nil && !ackedSet[id] {
				ackedSet[id] = true
				acked = append(acked, id)
			}
		}
		// What is on disk: one chat trigger per acknowledged input, in order.
		st, err := loadState(h.cfg.BotDir)
		if err != nil {
			if len(acked) == 0 {
				return
			}
			t.Fatal(err)
		}
		var stored []string
		for _, tr := range st.Backlog {
			if id, ok := strings.CutPrefix(tr.ID, "chat-"); ok {
				stored = append(stored, id)
			}
		}
		if strings.Join(stored, ",") != strings.Join(acked, ",") {
			t.Fatalf("acknowledged %v, stored %v", acked, stored)
		}
	})
}

// newPropHost is newTestHost for one rapid run: its own bot dir, no engine.
func newPropHost(t *rapid.T) *Host {
	dir, err := os.MkdirTemp("", "hostprop")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	h, err := New(Config{BotDir: dir, Listener: ln, Endpoint: ln.Addr().String(),
		Launch: func(context.Context, map[string]string) error { return errors.New("no engine in this test") },
		Post:   func(context.Context, Item) error { return nil }})
	if err != nil {
		t.Fatal(err)
	}
	return h
}

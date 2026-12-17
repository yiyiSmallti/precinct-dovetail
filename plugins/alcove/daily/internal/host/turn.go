package host

import (
	"fmt"
	"strings"
	"time"

	alcove "github.com/yiyiSmallti/precinct-dovetail/sdk/alcove-plugin-go"
)

// A turn of the main Session that does not finish (its runtime went away,
// the model failed, Alcove was closed meanwhile) answers nobody: what it was
// given counts as delivered, so nothing runs it again. The host is the one
// that sees it, and tells the person. On 2026-12-16 one ended like that and
// the person found out two hours later, by asking again.

// openTurn is a turn the runtime took and has not reported the end of. It is
// stored before the runtime is asked, so closing Alcove does not lose it.
type openTurn struct {
	Runtime string    `json:"runtime"`
	Session string    `json:"session"`
	At      time.Time `json:"at"`
}

// runtimeGone starts Alcove's error for a turn whose runtime went away.
const runtimeGone = "the session did not finish:"

// housekeeping Sessions work while the person is away; a job cut off there
// is run again by the engine, and is no news to the person.
func housekeeping(session string) bool { return strings.HasPrefix(session, "housekeeping-") }

// turnStarts records that session is about to be prompted, and reports
// whether that begins a turn rather than adding to the one that runs.
func (h *Host) turnStarts(runtime, session string) bool {
	if housekeeping(session) {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if t := h.st.Turn; t != nil {
		if t.Runtime == runtime && t.Session == session {
			return false
		}
		h.turnLostLocked(t, "运行它的程序退出了。")
	}
	h.st.Turn = &openTurn{Runtime: runtime, Session: session, At: h.cfg.Now()}
	h.saveLocked()
	return true
}

// turnNotRunning forgets the turn: the prompt was refused, or only stored.
// The engine sends a refused one again.
func (h *Host) turnNotRunning(runtime, session string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if t := h.st.Turn; t != nil && t.Runtime == runtime && t.Session == session {
		h.st.Turn = nil
		h.saveLocked()
	}
}

// turnEnds takes the end of the recorded turn, with the engine attached or
// not, and reports whether ev was it.
func (h *Host) turnEnds(ev alcove.SessionIdle) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	t := h.st.Turn
	if t == nil || t.Runtime != ev.RuntimeID || t.Session != ev.SessionID {
		return false
	}
	if ev.Error != "" && !ev.Stopped {
		why := "原因：" + clip(strings.TrimSpace(ev.Error), 300)
		if strings.HasPrefix(ev.Error, runtimeGone) {
			h.logf("warn", "the turn's runtime: %s", ev.Error)
			why = "运行它的程序意外退出了。"
		}
		h.turnLostLocked(t, why)
	}
	h.st.Turn = nil
	h.saveLocked()
	h.poke()
	return true
}

// turnLeft tells of a turn the last run of this plugin left open: whatever
// ran it is gone with it.
func (h *Host) turnLeft() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if t := h.st.Turn; t != nil {
		h.turnLostLocked(t, "当时 Alcove 关掉或重启了。")
		h.st.Turn = nil
		h.saveLocked()
	}
}

func (h *Host) turnLostLocked(t *openTurn, why string) {
	h.logf("warn", "a turn begun %s did not finish: %s", t.At.Format(time.RFC3339), why)
	if h.cfg.OrgListener != nil {
		return // org turns are run again by cloister
	}
	h.st.Notices = append(h.st.Notices, notice{ID: "turn-lost-" + newID(), TS: h.cfg.Now(),
		Text: fmt.Sprintf("%s 开始的这一轮中途断了，没有做完。%s\n\n回「继续」，我就接着做。", t.At.Local().Format("15:04"), why)})
}

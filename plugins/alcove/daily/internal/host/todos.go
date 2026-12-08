package host

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// The person's to-do list. The engine owns it (the model adds and ticks off
// to-dos with its tools) and sends it with todo.sync; the 待办 page changes
// it here at once and hands each change to the engine (todo.add, todo.done,
// todo.remove), queued in Removals like the other changes made here, so a
// sync arriving before the engine took one does not undo it.

// AddTodo adds a to-do from the page.
func (h *Host) AddTodo(text string) error {
	text = strings.TrimSpace(text)
	if text == "" {
		return fmt.Errorf("待办内容不能为空")
	}
	if len([]rune(text)) > 500 {
		text = string([]rune(text)[:500])
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	t := Todo{ID: "todo-" + newID(), At: h.cfg.Now().UTC().Format(time.RFC3339Nano), Text: text}
	h.st.Todos = append([]Todo{t}, h.st.Todos...)
	return h.queueLocked(Removal{Kind: "add", ID: t.ID, Text: text})
}

// TodoDone ticks a to-do off, or opens it again.
func (h *Host) TodoDone(id string, done bool) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	t := h.todoLocked(id)
	if t == nil {
		return fmt.Errorf("no to-do %q", id)
	}
	kind := "reopen"
	t.DoneAt = ""
	if done {
		kind, t.DoneAt = "done", h.cfg.Now().UTC().Format(time.RFC3339Nano)
	}
	return h.queueLocked(Removal{Kind: kind, ID: id})
}

// RemoveTodo deletes a to-do from the page.
func (h *Host) RemoveTodo(id string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	for i, t := range h.st.Todos {
		if t.ID == id {
			h.st.Todos = append(h.st.Todos[:i], h.st.Todos[i+1:]...)
			return h.queueLocked(Removal{Kind: "todo", ID: id})
		}
	}
	return fmt.Errorf("no to-do %q", id)
}

func (h *Host) todoLocked(id string) *Todo {
	for i := range h.st.Todos {
		if h.st.Todos[i].ID == id {
			return &h.st.Todos[i]
		}
	}
	return nil
}

// queueLocked records a change for the engine, saves, refreshes the pages
// and wakes the loop; the engine is started for it.
func (h *Host) queueLocked(r Removal) error {
	h.st.Removals = append(h.st.Removals, r)
	if err := h.saveLocked(); err != nil {
		return err
	}
	h.changedLocked()
	h.poke()
	return nil
}

// syncTodosLocked takes the engine's todo.sync, keeping the changes the
// engine has not taken yet.
func (h *Host) syncTodosLocked(list []Todo) {
	out := make([]Todo, 0, len(list))
	seen := map[string]bool{}
	for _, t := range list {
		if t.ID == "" || h.removingLocked("todo", t.ID) {
			continue
		}
		for _, r := range h.st.Removals {
			if r.ID != t.ID {
				continue
			}
			switch r.Kind {
			case "done":
				if t.DoneAt == "" {
					t.DoneAt = h.cfg.Now().UTC().Format(time.RFC3339Nano)
				}
			case "reopen":
				t.DoneAt = ""
			}
		}
		seen[t.ID] = true
		out = append(out, t)
	}
	// Added here and not stored by the engine yet: still listed.
	for _, r := range h.st.Removals {
		if r.Kind == "add" && !seen[r.ID] {
			if t := h.todoLocked(r.ID); t != nil {
				out = append([]Todo{*t}, out...)
			}
		}
	}
	h.st.Todos = out
}

// removalCall is the engine method and params for a queued change.
// removalTID names a queued change in flight; a memory-edit changed after it
// was sent has a newer Rev and so another name.
func removalTID(r Removal) string {
	return r.Kind + ":" + r.ID + "#" + strconv.Itoa(r.Rev)
}

func removalCall(r Removal) (string, any) {
	switch r.Kind {
	case "schedule":
		return "schedule.remove", map[string]string{"id": r.ID}
	case "memory":
		return "memory.forget", map[string]string{"id": r.ID}
	case "untidy":
		return "memory.untidy", map[string]string{"item": r.ID}
	case "todo":
		return "todo.remove", map[string]string{"id": r.ID}
	case "done", "reopen":
		return "todo.done", map[string]any{"id": r.ID, "done": r.Kind == "done"}
	case "add":
		return "todo.add", map[string]string{"id": r.ID, "text": r.Text}
	case "profile-off", "profile-on":
		return "profile.set", map[string]any{"id": r.ID, "active": r.Kind == "profile-on"}
	case "automation":
		return "automation.accept", r.Params
	case "tidy":
		return "tidy.run", map[string]string{"id": r.ID, "text": r.Text}
	case "memory-edit":
		// Each carries the queued change's id as its op: sent again after a
		// lost answer, the engine changes what it already wrote (a new memory,
		// or the one an edit superseded the old with).
		var p map[string]any
		if json.Unmarshal(r.Params, &p) == nil && p != nil {
			p["op"] = r.ID
			return "memory.edit", p
		}
		return "memory.edit", r.Params
	case "personal-history":
		return "history.personal", r.Params
	case "export":
		return "memory.export", struct{}{}
	case "forget-day":
		if len(r.Params) > 0 {
			return "history.forget", r.Params
		}
		// One queued before the span was kept has its cutoff in Text.
		params := map[string]string{"day": r.ID}
		if r.Text != "" {
			params["at"] = r.Text
		}
		return "history.forget", params
	}
	return "", nil
}

package host

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/yiyiSmallti/precinct-dovetail/sdk/alcove-plugin-go/jsonrpc"
)

type orgProjectCommand struct {
	TurnID  string          `json:"turn_id"`
	EventID string          `json:"event_id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

type orgProjectUpdate struct {
	Seq      int64           `json:"seq"`
	TaskID   string          `json:"taskId"`
	TicketID string          `json:"ticketId"`
	Event    json.RawMessage `json:"event"`
}

func (h *Host) receiveProjectTaskUpdates(raw json.RawMessage) (any, error) {
	var updates []orgProjectUpdate
	if err := json.Unmarshal(raw, &updates); err != nil {
		return nil, jsonrpc.Errorf(jsonrpc.CodeInvalidParams, "invalid project task updates")
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.projectLinkActiveLocked() {
		return nil, jsonrpc.Errorf(CodeRetryLater, "the org bot is not active on this device")
	}
	latest := h.projectUpdatesAck
	if n := len(h.projectUpdates); n > 0 {
		latest = h.projectUpdates[n-1].Seq
	}
	for _, update := range updates {
		if update.Seq > latest && update.TaskID != "" && update.TicketID != "" && len(update.Event) > 0 {
			h.projectUpdates = append(h.projectUpdates, update)
			latest = update.Seq
		}
	}
	h.poke()
	return map[string]bool{"ok": true}, nil
}

// receiveProjectLocalEvents takes task.update events of project tasks that
// cloister runs on this device with a local executor (ADR 0008): they go to
// the engine like a local task's, once per event id. Bothost's sequenced
// updates are a separate stream.
func (h *Host) receiveProjectLocalEvents(raw json.RawMessage) (any, error) {
	var updates []TaskUpdate
	if err := json.Unmarshal(raw, &updates); err != nil {
		return nil, jsonrpc.Errorf(jsonrpc.CodeInvalidParams, "invalid project local events")
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.projectLinkActiveLocked() {
		return nil, jsonrpc.Errorf(CodeRetryLater, "the org bot is not active on this device")
	}
	seen := map[any]bool{}
	for _, u := range h.st.TaskEvents {
		seen[u.Event["id"]] = true
	}
	for _, u := range updates {
		id, _ := u.Event["id"].(string)
		if u.TaskID == "" || u.TicketID == "" || id == "" || seen[id] {
			continue
		}
		seen[id] = true
		h.st.TaskEvents = append(h.st.TaskEvents, u)
	}
	if err := h.saveLocked(); err != nil {
		return nil, jsonrpc.Errorf(CodeRetryLater, "storing the events: %v", err)
	}
	h.poke()
	return map[string]bool{"ok": true}, nil
}

func (h *Host) forwardProjectTask(ctx context.Context, e *session, operation string, params any) (any, error) {
	h.mu.Lock()
	o := h.org
	ok := h.engine == e && e.route == h.route && h.projectLinkActiveLocked()
	if ok {
		h.activity = h.cfg.Now()
	}
	h.mu.Unlock()
	if !ok || o == nil {
		return nil, jsonrpc.Errorf(CodeRetryLater, "the active org host is not connected")
	}
	var result json.RawMessage
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := o.conn.Call(ctx, "org.project.task."+operation, params, &result); err != nil {
		if jsonrpc.IsCode(err, jsonrpc.CodeInvalidParams) {
			return nil, err
		}
		return nil, jsonrpc.Errorf(CodeRetryLater, "%v", err)
	}
	return result, nil
}

func (h *Host) projectTask(ctx context.Context, e *session, method string, raw json.RawMessage) (any, error) {
	if method == "task.launch" {
		var task struct {
			Origin    string `json:"origin"`
			TriggerID string `json:"triggerId"`
		}
		if json.Unmarshal(raw, &task) != nil || task.Origin != "project" || task.TriggerID == "" {
			return nil, jsonrpc.Errorf(CodeUnsupported, "the org host runs only project tasks")
		}
	}
	if h.cfg.ProjectCode != nil {
		forward := func(ctx context.Context, op string, params any) (json.RawMessage, error) {
			res, err := h.forwardProjectTask(ctx, e, op, params)
			if err != nil {
				return nil, err
			}
			raw, _ := res.(json.RawMessage)
			return raw, nil
		}
		if handled, res, err := h.cfg.ProjectCode(ctx, method, raw, forward); handled {
			return res, err
		}
	}
	return h.forwardProjectTask(ctx, e, strings.TrimPrefix(method, "task."), raw)
}

// ProjectEvents takes task.update events of the project tasks this host
// runs itself (Config.ProjectCode), like the cloister plugin's
// org.project.local_events: each goes to the engine once, by event id.
func (h *Host) ProjectEvents(updates []TaskUpdate) error {
	raw, err := json.Marshal(updates)
	if err != nil {
		return err
	}
	_, err = h.receiveProjectLocalEvents(raw)
	return err
}

const projectAppliedPrefix = "org-project-turn:" // also written by older Daily versions
const projectSettledPrefix = "org-project-settled:"

// Commands use a durable handoff like org.deliver. Application and
// settlement are recorded separately so a restart can resume the latter.
func (h *Host) orgProjectCommand(raw json.RawMessage) (any, error) {
	var command orgProjectCommand
	var params struct {
		Thread  ThreadRef `json:"thread"`
		EventID string    `json:"eventId"`
	}
	if err := json.Unmarshal(raw, &command); err != nil || command.TurnID == "" || command.EventID == "" ||
		(command.Method != "thread.stop" && command.Method != "thread.closed") ||
		json.Unmarshal(command.Params, &params) != nil || params.EventID != command.EventID ||
		params.Thread.Source != "org" || params.Thread.ID == "" {
		return nil, jsonrpc.Errorf(jsonrpc.CodeInvalidParams, "invalid org project command")
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.st.OrgPrimary == nil || !*h.st.OrgPrimary {
		return nil, jsonrpc.Errorf(CodeRetryLater, "the org bot is not active on this device")
	}
	if _, exists := h.st.OrgTurns[command.TurnID]; exists {
		return map[string]bool{"ok": true}, nil
	}
	_, applied := h.st.Inputs[projectAppliedPrefix+command.TurnID]
	_, settled := h.st.Inputs[projectSettledPrefix+command.TurnID]
	turn := &orgTurn{At: h.cfg.Now(), Project: true, Done: settled}
	previous := h.st.OrgProjectCommands
	if !applied && !settled {
		turn.Pending = 1
		h.st.OrgProjectCommands = append(previous, command)
	}
	h.st.OrgTurns[command.TurnID] = turn
	if err := h.saveLocked(); err != nil {
		h.st.OrgProjectCommands = previous
		delete(h.st.OrgTurns, command.TurnID)
		return nil, jsonrpc.Errorf(CodeRetryLater, "storing the project command: %v", err)
	}
	h.activity = h.cfg.Now()
	h.poke()
	return map[string]bool{"ok": true}, nil
}

func (h *Host) pendingProjectCommandLocked() bool {
	return len(h.st.OrgProjectCommands) != 0 && h.st.OrgPrimary != nil && *h.st.OrgPrimary &&
		(h.engine == nil || !h.engine.noProjectCommands)
}

func (h *Host) projectLinkActiveLocked() bool {
	return h.org != nil && h.org.primary != nil && *h.org.primary && h.st.OrgPrimary != nil && *h.st.OrgPrimary
}

func (h *Host) projectAwaitingSettleLocked() bool {
	if !h.projectLinkActiveLocked() {
		return false
	}
	for _, turn := range h.st.OrgTurns {
		if turn.Project && !turn.Done && turn.Pending == 0 {
			return true
		}
	}
	return false
}

func (h *Host) finishProjectCommandLocked(turnID string) error {
	commands := h.st.OrgProjectCommands
	if len(commands) == 0 || commands[0].TurnID != turnID {
		return nil // the organization was cleared while the engine was applying it
	}
	turn := h.st.OrgTurns[turnID]
	prior := *turn
	turn.Pending = 0
	key := projectAppliedPrefix + turnID
	h.st.Inputs[key] = h.cfg.Now()
	h.st.OrgProjectCommands = commands[1:]
	if err := h.saveLocked(); err != nil {
		delete(h.st.Inputs, key)
		h.st.OrgProjectCommands = commands
		*turn = prior
		return err
	}
	return nil
}

// ChatIssue hands cloister an Issue the person typed as /issue in a chat
// (the sidecar's chatissue.go). It is the one org link call that runs as
// the person rather than as Index, so it comes only from what the person
// typed, never from the engine: no engine → host method reaches it.
func (h *Host) ChatIssue(ctx context.Context, title, body string) (json.RawMessage, error) {
	h.mu.Lock()
	o := h.org
	ok := o != nil && o.attached
	h.mu.Unlock()
	if !ok {
		return nil, errors.New("还没连上组织：连廊插件没在运行，或这台设备还没加入组织")
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var result json.RawMessage
	if err := o.conn.Call(ctx, "org.project.task.issue-create", map[string]string{"title": title, "body": body}, &result); err != nil {
		return nil, err
	}
	return result, nil
}

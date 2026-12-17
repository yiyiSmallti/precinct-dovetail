package host

import (
	"context"
	"encoding/json"

	alcove "github.com/yiyiSmallti/precinct-dovetail/sdk/alcove-plugin-go"
	"github.com/yiyiSmallti/precinct-dovetail/sdk/alcove-plugin-go/jsonrpc"
)

type AgentHost interface {
	EnsureRuntimeWith(context.Context, alcove.RuntimeRequest) (alcove.RuntimeInfo, error)
	RuntimePrompt(context.Context, string, alcove.RuntimePromptRequest) (alcove.RuntimePromptResult, error)
	RuntimeCancel(context.Context, string, string) (bool, error)
}

func (s *session) agent(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	h := s.h
	api := h.cfg.Agents
	if api == nil {
		return nil, jsonrpc.Errorf(CodeUnsupported, "agents unavailable")
	}
	if method == "agent.ensure" {
		s.ensureMu.Lock()
		defer s.ensureMu.Unlock()
		// The personal bot's main session reads 关于我 (ADR 0010 decision
		// 4); the org bot's never does.
		r, err := api.EnsureRuntimeWith(ctx, alcove.RuntimeRequest{Profile: "daily", Cwd: h.cfg.BotDir, Kind: "index", Generation: s.route,
			Personal: h.cfg.SoulWriter != nil && h.cfg.OrgListener == nil})
		if err != nil {
			return nil, jsonrpc.Errorf(CodeRetryLater, "ensuring Index: %v", err)
		}
		if r.RuntimeID == "" || r.Home == "" {
			return nil, jsonrpc.Errorf(CodeRetryLater, "runtime.ensure omitted runtimeId or home")
		}
		h.mu.Lock()
		if s.agentRuntimes == nil {
			s.agentRuntimes = make(map[string]bool)
		}
		s.agentRuntimes[r.RuntimeID] = true
		s.runtimeID = r.RuntimeID
		h.mu.Unlock()
		return map[string]string{"runtimeId": r.RuntimeID, "home": r.Home}, nil
	}
	h.mu.Lock()
	id := s.runtimeID
	h.mu.Unlock()
	if id == "" {
		return nil, jsonrpc.Errorf(CodeRetryLater, "ensure an agent runtime first")
	}
	var out any
	var err error
	if method == "agent.prompt" {
		var q alcove.RuntimePromptRequest
		if json.Unmarshal(raw, &q) != nil || q.SessionID == "" {
			return nil, jsonrpc.Errorf(jsonrpc.CodeInvalidParams, "invalid agent.prompt parameters")
		}
		began := h.turnStarts(id, q.SessionID)
		var res alcove.RuntimePromptResult
		res, err = api.RuntimePrompt(ctx, id, q)
		if began && (err != nil || !res.Running) {
			h.turnNotRunning(id, q.SessionID)
		}
		out = res
	} else {
		var q struct {
			SessionID string `json:"sessionId"`
		}
		if json.Unmarshal(raw, &q) != nil || q.SessionID == "" {
			return nil, jsonrpc.Errorf(jsonrpc.CodeInvalidParams, "agent.cancel needs sessionId")
		}
		var cancelled bool
		cancelled, err = api.RuntimeCancel(ctx, id, q.SessionID)
		out = map[string]bool{"cancelled": cancelled}
	}
	if jsonrpc.IsCode(err, -32030) {
		h.mu.Lock()
		if s.runtimeID == id {
			s.runtimeID = ""
		}
		h.mu.Unlock()
		return nil, jsonrpc.Errorf(CodeRetryLater, "runtime no longer available: %v", err)
	}
	return out, err
}

// AgentIdle delivers to the engine connection that ensured this runtime.
func (h *Host) AgentIdle(ev alcove.SessionIdle) bool {
	mine := h.turnEnds(ev)
	h.mu.Lock()
	s := h.engine
	owned := s != nil && s.agentRuntimes[ev.RuntimeID]
	h.mu.Unlock()
	if owned {
		if err := s.conn.Notify("agent.idle", ev); err != nil {
			h.logf("warn", "agent.idle: %v", err)
		}
	}
	return owned || mine
}

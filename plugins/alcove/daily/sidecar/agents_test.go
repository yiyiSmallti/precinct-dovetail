package main

// Two engine processes can share session names. An idle notification for
// one must never reach the other, even after re-ensuring a stale runtime.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	alcove "github.com/yiyiSmallti/precinct-dovetail/sdk/alcove-plugin-go"
	"github.com/yiyiSmallti/precinct-dovetail/sdk/alcove-plugin-go/jsonrpc"
)

func TestPersonalAndOrgAgentSessions(t *testing.T) {
	data := t.TempDir()
	t.Setenv("ALCOVE_DATA_DIR", data)
	a := &fakeAlcove{t: t, botDir: filepath.Join(data, BotDir), fixture: "testdata/agent-engine.mjs"}
	a.agentRequest = func(method string, raw json.RawMessage) (any, error) {
		var q map[string]any
		if err := json.Unmarshal(raw, &q); err != nil {
			return nil, err
		}
		switch method {
		case "runtime.ensure":
			for _, bot := range []string{BotDir, OrgBotDir} {
				dir := filepath.Join(data, bot)
				if gen, _ := q["routeGeneration"].(string); gen != "" && reflect.DeepEqual(q, map[string]any{"kind": "index", "profile": "daily", "cwd": dir, "routeGeneration": gen}) {
					return alcove.RuntimeInfo{Kind: "index", RuntimeID: bot, Home: filepath.Join(dir, ".alcove-index")}, nil
				}
			}
		case "session.prompt":
			if q["messageId"] == "stale" {
				return nil, jsonrpc.Errorf(-32030, "runtime replaced")
			}
			bot, _ := q["runtimeId"].(string)
			want := map[string]any{"runtimeId": bot, "sessionId": "shared", "messageId": bot, "text": bot, "mode": "steer",
				"agent": map[string]any{"systemPrompt": bot, "tools": []any{}, "model": "tool"}}
			if reflect.DeepEqual(q, want) {
				return alcove.RuntimePromptResult{MessageID: bot, Duplicate: true, Running: true}, nil
			}
		case "session.cancel":
			if q["sessionId"] == "shared" && (q["runtimeId"] == BotDir || q["runtimeId"] == OrgBotDir) {
				return map[string]bool{"cancelled": true}, nil
			}
		}
		return nil, fmt.Errorf("unexpected %s fields", method)
	}
	ctx := t.Context()
	stop := a.start(ctx)
	defer stop()
	a.input(ctx, "personal", "wake")
	if err := a.pluginRef.org.Input("org", "wake", time.Now()); err != nil {
		t.Fatal(err)
	}
	for _, bot := range []string{BotDir, OrgBotDir} {
		a.waitFor(bot+" agent", func() bool {
			id, _ := os.ReadFile(filepath.Join(data, bot, "agent-ready"))
			return string(id) == bot
		})
	}
	for _, bot := range []string{OrgBotDir, BotDir} {
		ev := alcove.SessionIdle{RuntimeID: bot, SessionID: "shared", Text: bot}
		if err := a.conn.Notify("onSessionIdle", ev); err != nil {
			t.Fatal(err)
		}
		want, _ := json.Marshal(ev)
		a.waitFor(bot+" idle", func() bool {
			b, _ := os.ReadFile(filepath.Join(data, bot, "idle-events"))
			return string(b) == string(want)+"\n"
		})
	}
}

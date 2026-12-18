package main

import (
	"context"
	"strings"
	"testing"

	alcove "github.com/yiyiSmallti/precinct-dovetail/sdk/alcove-plugin-go"

	"github.com/yiyiSmallti/precinct-dovetail/plugins/alcove/daily/internal/host"
)

// The device's ready executors in these tests: ids are the runtimes' kinds.
var deviceExecutors = []host.ExecutorInfo{
	{ID: "index", Label: "Index", Kind: "index"},
	{ID: "claude-code", Label: "Claude Code", Kind: "claude-code", Mode: "managed"},
	{ID: "codex-native", Label: "Codex(本机)", Kind: "codex-native", Mode: "native"},
}

func ids(list []host.ExecutorInfo) string {
	var out []string
	for _, e := range list {
		out = append(out, e.ID)
	}
	return strings.Join(out, ",")
}

func TestBotExecutorsFilter(t *testing.T) {
	for _, c := range []struct {
		hands []string
		want  string
	}{
		{nil, "index,claude-code,codex-native"},                               // no list: as before
		{[]string{"codex-native", "claude-code"}, "codex-native,claude-code"}, // the bot's order
		{[]string{"codex", "claude-code"}, "claude-code"},                     // exact kind: codex is not codex-native
		{[]string{"pi"}, ""}, // none ready: none, not all
	} {
		got := botExecutors(deviceExecutors, c.hands)
		if ids(got) != c.want {
			t.Errorf("hands %v: got %q, want %q", c.hands, ids(got), c.want)
		}
		if got == nil {
			t.Errorf("hands %v: nil list (hello would send null)", c.hands)
		}
	}
}

// botsWith is a bots whose last list is infos.
func botsWith(infos ...alcove.BotInfo) *bots {
	b := &bots{}
	b.list.Store(&infos)
	return b
}

func TestBotStartTask(t *testing.T) {
	all := func(context.Context) ([]host.ExecutorInfo, error) { return deviceExecutors, nil }
	b := botsWith(
		alcove.BotInfo{ID: "coder", Name: "编码", Executors: []string{"codex-native"}},
		alcove.BotInfo{ID: "two", Name: "两手", Executors: []string{"pi", "claude-code", "codex-native"}},
		alcove.BotInfo{ID: "plain", Name: "普通"},
		alcove.BotInfo{ID: "idle", Name: "闲置", Executors: []string{"pi"}},
	)
	var started []host.TaskRequest
	start := func(_ context.Context, req host.TaskRequest) (host.TaskStart, error) {
		started = append(started, req)
		return host.TaskStart{Accepted: true}, nil
	}
	run := func(bot string, req host.TaskRequest) (host.TaskStart, string) {
		t.Helper()
		started = nil
		res, err := b.startTaskOf(bot, start, all)(context.Background(), req)
		if err != nil {
			t.Fatal(err)
		}
		if len(started) > 1 {
			t.Fatalf("started %d times", len(started))
		}
		if len(started) == 1 {
			return res, started[0].Executor
		}
		return res, "-"
	}

	// One executor: an accept that names none runs on it.
	if res, ex := run("coder", host.TaskRequest{ID: "t1"}); !res.Accepted || ex != "codex-native" {
		t.Fatalf("single default: %+v on %q", res, ex)
	}
	// Several: the first of the bot's own that is ready, not Alcove's default.
	if _, ex := run("two", host.TaskRequest{ID: "t2"}); ex != "claude-code" {
		t.Fatalf("first ready of the list: %q", ex)
	}
	// Named on the list: kept.
	if _, ex := run("two", host.TaskRequest{ID: "t3", Executor: "codex-native"}); ex != "codex-native" {
		t.Fatalf("named: %q", ex)
	}
	// Named off the list: refused, the reason names what it may use.
	res, ex := run("coder", host.TaskRequest{ID: "t4", Executor: "claude-code"})
	if res.Accepted || ex != "-" || !strings.Contains(res.Reason, "claude-code") || !strings.Contains(res.Reason, "只能用：codex-native") {
		t.Fatalf("off the list: %+v started %q", res, ex)
	}
	// A list none of which is ready here: refused with why, never all.
	res, ex = run("idle", host.TaskRequest{ID: "t5"})
	if res.Accepted || ex != "-" || !strings.Contains(res.Reason, "都没有就绪") || !strings.Contains(res.Reason, "pi") {
		t.Fatalf("none ready: %+v started %q", res, ex)
	}
	// No list (or an older Alcove): as before, Alcove's default.
	if res, ex := run("plain", host.TaskRequest{ID: "t6"}); !res.Accepted || ex != "" {
		t.Fatalf("no list: %+v on %q", res, ex)
	}
	if _, ex := run("plain", host.TaskRequest{ID: "t7", Executor: "index"}); ex != "index" {
		t.Fatalf("no list, named: %q", ex)
	}
	// A card's coding task naming none is Alcove's to place on the card's device.
	if _, ex := run("idle", host.TaskRequest{ID: "t8", CardID: "c1"}); ex != "" {
		t.Fatalf("card task: %q", ex)
	}

	// The engine's list follows the bot's, and its later edits.
	list, _ := b.executorsOf("two", all)(context.Background())
	if ids(list) != "claude-code,codex-native" {
		t.Fatalf("executorsOf two: %q", ids(list))
	}
	if list, _ := b.executorsOf("plain", all)(context.Background()); len(list) != len(deviceExecutors) {
		t.Fatalf("executorsOf plain: %q", ids(list))
	}
	b.list.Store(&[]alcove.BotInfo{{ID: "two", Executors: []string{"codex-native"}}})
	if list, _ := b.executorsOf("two", all)(context.Background()); ids(list) != "codex-native" {
		t.Fatalf("after an edit: %q", ids(list))
	}
}

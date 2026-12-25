package main

// T19 through the real sidecar: a bot's rooms (bots.list, onBotsChanged)
// reach its engine in host.hello and, when they change, in rooms.changed;
// an Alcove without rooms leaves everything as it was; the engine's
// card.create for/blocks go through to cards.create and reused comes back;
// and an onCardAnswer whose id starts "h-" is a Trigger that is no person's.

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	alcove "github.com/yiyiSmallti/precinct-dovetail/sdk/alcove-plugin-go"
)

// botsSetup is panelSetup with the bots capability: the sidecar runs a host
// (and an engine, once woken) per bot in bots.list.
func botsSetup(t *testing.T, bots []alcove.BotInfo) (context.Context, *fakeAlcove, func()) {
	t.Helper()
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not installed")
	}
	data := t.TempDir()
	t.Setenv("ALCOVE_DATA_DIR", data)
	t.Setenv("PRECINCT_DAILY_IDLE_AFTER", "700ms")
	for _, b := range bots {
		if err := os.MkdirAll(b.Dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	a := &fakeAlcove{t: t, botDir: filepath.Join(data, "bot"), items: map[string]alcove.InboxItem{},
		panel: map[string]alcove.PanelTask{}, fullCaps: true, cardsOn: true, bots: bots, botsOn: true,
		providers: alcove.RuntimeProvidersResult{LocalEnabled: true, Providers: []alcove.RuntimeProviderInfo{
			{Kind: "dsh", Title: "DeepSeek", Ready: true, Builtin: true},
		}}}
	stop := a.start(ctx)
	return ctx, a, func() { stop(); cancel() }
}

// engineStateIn is the fake engine's state as it keeps it in dir; empty
// while the engine has not written it yet (a poll goes on).
func engineStateIn(t *testing.T, dir string) map[string]any {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "fake-engine-state.json"))
	if os.IsNotExist(err) {
		return map[string]any{}
	}
	if err != nil {
		t.Fatal(err)
	}
	var st map[string]any
	if err := json.Unmarshal(b, &st); err != nil {
		return map[string]any{}
	}
	return st
}

// engineRooms is what the engine in dir took as its rooms (fake-engine's
// state.rooms: the hello's, replaced by rooms.changed).
func engineRooms(t *testing.T, dir string) []map[string]any {
	t.Helper()
	rooms, _ := engineStateIn(t, dir)["rooms"].([]any)
	out := make([]map[string]any, 0, len(rooms))
	for _, r := range rooms {
		if m, ok := r.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

func TestBotRoomsReachTheEngineAndFollowOnBotsChanged(t *testing.T) {
	xDir := filepath.Join(t.TempDir(), "bots", "x")
	room := func(peers []string, paused bool) alcove.BotRoom {
		return alcove.BotRoom{RoomID: "r1", Name: "发布组", Goal: "每周发一版", Members: []string{"me", "x", "y"}, Peers: peers, HasIndex: true, Paused: paused}
	}
	withRooms := alcove.BotInfo{ID: "x", Name: "阿桂", Source: "self", Dir: xDir, Persona: "你是阿桂", Rooms: []alcove.BotRoom{room([]string{"y"}, false)}}
	ctx, a, cleanup := botsSetup(t, []alcove.BotInfo{withRooms})
	defer cleanup()
	// The sidecar reads the list after its handshake: the bot's host starts,
	// and its engine, once woken, is told its rooms in host.hello.
	a.waitFor("bot x running", func() bool { return a.pluginRef.bots.host("x") != nil })
	if err := a.conn.Call(ctx, "onBotInput", alcove.BotInput{Bot: "x", ID: "in-x", Text: "你好", TS: "2026-11-01T00:00:00Z"}, nil); err != nil {
		t.Fatal(err)
	}
	a.waitFor("bot x hello with rooms", func() bool {
		rooms := engineRooms(t, xDir)
		return len(rooms) == 1 && rooms[0]["roomId"] == "r1"
	})
	first := engineRooms(t, xDir)[0]
	peers, _ := first["peers"].([]any)
	if first["name"] != "发布组" || first["goal"] != "每周发一版" || first["hasIndex"] != true || len(peers) != 1 || peers[0] != "y" {
		t.Fatalf("hello rooms %+v", first)
	}
	// Index has no rooms: it never sees for_card.
	a.input(ctx, "in-1", "你好")
	a.waitFor("index reply", a.shows("收到：你好"))
	if rooms := engineRooms(t, a.botDir); len(rooms) != 0 {
		t.Fatalf("Index's engine has rooms %+v", rooms)
	}
	// onBotsChanged with a changed list: the running engine is told.
	changed := withRooms
	changed.Rooms = []alcove.BotRoom{room([]string{"y"}, true), {RoomID: "r2", Name: "写作组", Members: []string{"me", "x", "w"}, Peers: []string{"w"}}}
	if err := a.conn.Notify("onBotsChanged", map[string]any{"bots": []alcove.BotInfo{changed}}); err != nil {
		t.Fatal(err)
	}
	a.waitFor("rooms.changed", func() bool { return len(engineRooms(t, xDir)) == 2 })
	rooms := engineRooms(t, xDir)
	if rooms[0]["paused"] != true || rooms[1]["name"] != "写作组" {
		t.Fatalf("rooms after change %+v", rooms)
	}
	// The engine may have gone idle meanwhile (the sidecar asks an idle one
	// to exit): the next wake's hello carries the list as it is then.
	old := withRooms
	old.Rooms = nil
	if err := a.conn.Notify("onBotsChanged", map[string]any{"bots": []alcove.BotInfo{old}}); err != nil {
		t.Fatal(err)
	}
	if err := a.conn.Call(ctx, "onBotInput", alcove.BotInput{Bot: "x", ID: "in-x2", Text: "还在吗", TS: "2026-11-01T00:02:00Z"}, nil); err != nil {
		t.Fatal(err)
	}
	a.waitFor("rooms emptied", func() bool { return len(engineRooms(t, xDir)) == 0 })
	// The engine's card.create for/blocks go through as the sidecar's
	// cards.create (by bot:x), and reused comes back in the answer.
	a.mu.Lock()
	a.cardsAnswers = []map[string]any{{"card": map[string]any{"id": "card-9", "state": "running"}, "reused": true}}
	a.mu.Unlock()
	if err := a.conn.Call(ctx, "onBotInput", alcove.BotInput{Bot: "x", ID: "in-x3", Text: "cardfor A y 做图表", TS: "2026-11-01T00:03:00Z"}, nil); err != nil {
		t.Fatal(err)
	}
	a.waitFor("card.create", func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		return len(a.cardsCreated) == 1
	})
	a.mu.Lock()
	made := a.cardsCreated[0]
	a.mu.Unlock()
	if made.By != "bot:x" || made.Card.For != "A" || !made.Card.Blocks || made.Card.Assignee != "y" || made.Card.Title != "做图表" {
		t.Fatalf("cards.create %+v", made)
	}
	a.waitFor("reused back to the engine", func() bool {
		ds, _ := engineStateIn(t, xDir)["delegations"].([]any)
		return len(ds) == 1 && ds[0].(map[string]any)["reused"] == true
	})
}

// An onCardAnswer whose id starts "h-" is the host's word about delegated
// work: the card's host queues a Trigger that is no person's, once, and
// the person's answer stays the person's.
func TestOnCardAnswerHostWordIsNotAPersons(t *testing.T) {
	// With the bots capability the personal bot is the board's "index".
	ctx, a, cleanup := botsSetup(t, nil)
	defer cleanup()
	a.waitFor("index host", func() bool { return a.pluginRef.bots.host("index") != nil })
	card := alcove.BoardCard{ID: "A", Title: "季度报告", Assignee: "index", State: "running"}
	if err := a.conn.Call(ctx, "onCardAssigned", map[string]any{"card": card}, nil); err != nil {
		t.Fatal(err)
	}
	word := alcove.CardAnswer{CardID: "A", ID: "h-1", Text: "「做图表」做完了，验收通过"}
	if err := a.conn.Call(ctx, "onCardAnswer", word, nil); err != nil {
		t.Fatal(err)
	}
	// A retry of the same word is a duplicate.
	if err := a.conn.Call(ctx, "onCardAnswer", word, nil); err != nil {
		t.Fatal(err)
	}
	if err := a.conn.Call(ctx, "onCardAnswer", alcove.CardAnswer{CardID: "A", ID: "u-1", Text: "保留"}, nil); err != nil {
		t.Fatal(err)
	}
	st := readHostState(t, a.botDir)
	backlog, _ := st["backlog"].([]any)
	if len(backlog) != 3 {
		t.Fatalf("backlog %+v", backlog)
	}
	got, _ := backlog[1].(map[string]any)
	person, _ := backlog[2].(map[string]any)
	meta, _ := got["meta"].(map[string]any)
	if got["human"] != false || meta["cardResult"] != true || got["id"] != "card-A-a-h-1" || meta["card"] != "A" {
		t.Fatalf("host word %+v", got)
	}
	if text, _ := got["text"].(string); !strings.Contains(text, "不是主人说的话") || !strings.Contains(text, "验收通过") {
		t.Fatalf("host word text %q", text)
	}
	if person["human"] != true || person["text"] != "保留" {
		t.Fatalf("person's answer %+v", person)
	}
	// The engine takes it as a Trigger like any other, deduped by id.
	a.input(ctx, "in-1", "你好")
	a.waitFor("trigger delivered", func() bool {
		triggers, _ := engineState(t, a)["triggers"].(map[string]any)
		_, ok := triggers["card-A-a-h-1"]
		return ok
	})
}

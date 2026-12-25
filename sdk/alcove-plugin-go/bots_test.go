package alcoveplugin

// Bots capability, T19: BotInfo carries the bot's rooms as Alcove lists them
// (and none from an Alcove before them), a CardAnswer whose id starts "h-"
// is the host's word about delegated work, and cards.create's result comes
// back whole (the card, and reused).

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

type botsPlugin struct {
	Base
	ready chan error
	bots  []BotInfo
	card  json.RawMessage
	host  *Host
}

func (p *botsPlugin) Ready(ctx context.Context, _ Hello, host *Host) (Ready, error) {
	// Host calls wait until the ready frame is out (SDK-H1), so they run on their own.
	p.host = host
	go func() {
		var err error
		if p.bots, err = host.BotsList(ctx); err != nil {
			p.ready <- err
			return
		}
		p.card, err = host.CardsCreateResult(ctx, "bot:x", CardDraft{Title: "做图表", Assignee: "y", For: "A", Blocks: true})
		p.ready <- err
	}()
	return Ready{Name: "t"}, nil
}

// answer replies to the plugin's next request with result.
func (w *wire) answer(t *testing.T, result string) map[string]json.RawMessage {
	t.Helper()
	for {
		frame := w.next(t, 5*time.Second)
		if frame == nil {
			t.Fatal("no frame")
		}
		if _, ok := frame["method"]; !ok {
			continue // the hello response or the ready frame
		}
		w.send(`{"jsonrpc":"2.0","id":` + string(frame["id"]) + `,"result":` + result + `}`)
		return frame
	}
}

func TestBotsListCarriesRoomsAndCardsCreateResultIsWhole(t *testing.T) {
	p := &botsPlugin{ready: make(chan error, 1)}
	w := start(t, p)
	defer w.stop()
	w.send(`{"jsonrpc":"2.0","id":"h","method":"hello","params":{"protocol":1,"alcoveVersion":"0.4.0"}}`)
	// One line: a frame is a line.
	list := w.answer(t, `{"bots":[{"id":"x","name":"阿桂","dir":"/tmp/x","persona":"p","permissions":{"assign":["y"]},"rooms":[{"roomId":"r1","name":"发布组","goal":"每周发一版","members":["me","x","y"],"peers":["y"],"hasIndex":true},{"roomId":"r2","name":"停用","members":["me"],"peers":["w"],"paused":true}]},{"id":"y","name":"写手","dir":"/tmp/y","persona":"p","permissions":{}}]}`)
	if string(list["method"]) != `"bots.list"` {
		t.Fatalf("first call %s", list["method"])
	}
	select {
	case err := <-p.ready:
		t.Fatalf("BotsList failed: %v", err)
	default:
	}
	created := w.answer(t, `{"card":{"id":"card-9","state":"running"},"reused":true}`)
	params, _ := json.Marshal(created["params"])
	if string(created["method"]) != `"cards.create"` || string(params) != `{"by":"bot:x","card":{"title":"做图表","assignee":"y","for":"A","blocks":true}}` {
		t.Fatalf("cards.create %s %s", created["method"], params)
	}
	if err := <-p.ready; err != nil {
		t.Fatal(err)
	}
	x := p.bots[0]
	if len(p.bots) != 2 || len(x.Rooms) != 2 || x.Rooms[0].RoomID != "r1" || x.Rooms[0].Name != "发布组" || x.Rooms[0].Goal != "每周发一版" ||
		!x.Rooms[0].HasIndex || x.Rooms[0].Paused || len(x.Rooms[0].Peers) != 1 || x.Rooms[0].Peers[0] != "y" || len(x.Rooms[0].Members) != 3 {
		t.Fatalf("rooms of x %+v", x.Rooms)
	}
	if p.bots[1].Rooms != nil || p.bots[1].Name != "写手" {
		t.Fatalf("a bot without rooms must have none, got %+v", p.bots[1])
	}
	if x.Rooms[1].RoomID != "r2" || !x.Rooms[1].Paused || x.Rooms[1].Goal != "" || x.Rooms[1].HasIndex {
		t.Fatalf("rooms of x [1] %+v", x.Rooms[1])
	}
	if string(p.card) != `{"card":{"id":"card-9","state":"running"},"reused":true}` {
		t.Fatalf("cards.create result %s", p.card)
	}
}

// An Alcove before T19 lists bots without rooms and answers cards.create
// with the card alone: both read as before.
func TestOldAlcoveBotsWithoutRooms(t *testing.T) {
	p := &botsPlugin{ready: make(chan error, 1)}
	w := start(t, p)
	defer w.stop()
	w.send(`{"jsonrpc":"2.0","id":"h","method":"hello","params":{"protocol":1,"alcoveVersion":"0.4.0"}}`)
	w.answer(t, `{"bots":[{"id":"x","name":"阿桂","dir":"/tmp/x","persona":"p","permissions":{"assign":[]}}]}`)
	w.answer(t, `{"card":{"id":"card-1","state":"queued"}}`)
	if err := <-p.ready; err != nil {
		t.Fatal(err)
	}
	if len(p.bots) != 1 || p.bots[0].Rooms != nil || string(p.card) != `{"card":{"id":"card-1","state":"queued"}}` {
		t.Fatalf("old Alcove: bots %+v card %s", p.bots, p.card)
	}
}

func TestCardAnswerHostAnswer(t *testing.T) {
	if !(CardAnswer{ID: "h-1"}).HostAnswer() || (CardAnswer{ID: "u-1"}).HostAnswer() || (CardAnswer{}).HostAnswer() || (CardAnswer{ID: "h"}).HostAnswer() {
		t.Fatal("only an id starting h- is the host's word")
	}
}

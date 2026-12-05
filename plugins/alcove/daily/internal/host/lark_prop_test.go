package host

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

// fakeLarkCLI writes a lark-cli stand-in that records each call's arguments,
// one line per call, and returns its path and a reader of the calls so far.
func fakeLarkCLI(t *rapid.T) (string, func() []string) {
	dir, err := os.MkdirTemp("", "fakelark")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	log := filepath.Join(dir, "calls.log")
	cli := filepath.Join(dir, "lark-cli")
	script := "#!/bin/sh\necho \"$*\" >> '" + log + "'\n"
	if err := os.WriteFile(cli, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return cli, func() []string {
		b, _ := os.ReadFile(log)
		s := strings.TrimSpace(string(b))
		if s == "" {
			return nil
		}
		return strings.Split(s, "\n")
	}
}

// [N04 43102a4] A Feishu message enters the backlog only while the channel
// is on and the consumer that read it is still the current one; a line read
// before the channel was turned off or restarted is dropped. Only the bound
// owner's messages count, and a repeated message id is taken once.
func TestProp_LarkEventsOnlyWhileOn(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		h := newPropHost(t)
		defer h.Close()
		cli, _ := fakeLarkCLI(t)
		h.mu.Lock()
		h.st.Lark = LarkState{On: true, CLI: cli, Owner: "ou_owner", Chat: "oc_chat"}
		h.mu.Unlock()
		// consumer is the context of the consumer that reads the events;
		// a new one replaces it on a restart.
		var cancels []context.CancelFunc
		defer func() {
			for _, c := range cancels {
				c()
			}
		}()
		consumer := func() (context.Context, context.CancelFunc) {
			c, stop := context.WithCancel(context.Background())
			cancels = append(cancels, stop)
			return c, stop
		}
		ctx, cancel := consumer()

		on := true
		live := true
		seen := map[string]bool{}
		var want []string
		steps := rapid.IntRange(1, 25).Draw(t, "steps")
		for i := 0; i < steps; i++ {
			switch rapid.IntRange(0, 4).Draw(t, "op") {
			case 0: // turn the channel off or on (as SetLark would: the consumer is restarted)
				on = !on
				h.mu.Lock()
				h.st.Lark.On = on
				cancel()
				h.mu.Unlock()
				live = false
			case 1: // a new consumer starts
				ctx, cancel = consumer()
				live = true
			default: // an event line arrives at the consumer of ctx
				id := rapid.SampledFrom([]string{"m1", "m2", "m3", "m4", "m5", "m6"}).Draw(t, "id")
				owner := rapid.Bool().Draw(t, "fromOwner")
				sender := "ou_other"
				if owner {
					sender = "ou_owner"
				}
				line, _ := json.Marshal(larkEvent{MessageID: id, ChatID: "oc_chat", ChatType: "p2p", SenderID: sender, SenderType: "user", Content: "hi " + id, CreateTime: "1767225600000"})
				h.larkMessage(ctx, line)
				if on && live && !seen[id] {
					seen[id] = true
					if owner {
						want = append(want, "lark-"+id)
					}
				}
			}
		}
		h.mu.Lock()
		var got []string
		for _, tr := range h.st.Backlog {
			got = append(got, tr.ID)
		}
		h.mu.Unlock()
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Fatalf("backlog %v, want %v", got, want)
		}
	})
}

// [N05 7d5da5e 8c32f37] [N06 7eb5e62 c31eaef] channel.send to Feishu and the
// reminder mirror reach lark-cli only while the channel is on and the chat is
// still the bound one; otherwise the send is dropped (larkSend) or refused
// (larkPush), never delivered to whoever is bound now.
func TestProp_LarkSendsOnlyToBoundChatWhileOn(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		h := newPropHost(t)
		defer h.Close()
		cli, calls := fakeLarkCLI(t)
		ctx := context.Background()
		n := 0
		steps := rapid.IntRange(1, 12).Draw(t, "steps")
		for i := 0; i < steps; i++ {
			on := rapid.Bool().Draw(t, "on")
			bound := rapid.SampledFrom([]string{"", "oc_a", "oc_b"}).Draw(t, "bound")
			target := rapid.SampledFrom([]string{"oc_a", "oc_b"}).Draw(t, "target")
			h.mu.Lock()
			h.st.Lark = LarkState{On: on, CLI: cli, Owner: "ou_x", Chat: bound}
			h.mu.Unlock()
			deliverable := on && bound != "" && target == bound
			if rapid.Bool().Draw(t, "push") {
				err := h.larkPush(ctx, target, "remind")
				if deliverable {
					n++
					if err != nil {
						t.Fatalf("push to bound chat %s failed: %v", target, err)
					}
				} else if err == nil {
					t.Fatalf("push on=%v bound=%q target=%q not refused", on, bound, target)
				}
			} else {
				addr := map[string]string{"chatId": target}
				if rapid.Bool().Draw(t, "reply") {
					addr["messageId"] = "om_1"
				}
				res, err := h.larkSend(ctx, OutboxMessage{ID: "out", Text: "hello"}, ChannelRef{Source: larkSource, Address: addr})
				if err != nil {
					t.Fatalf("send: %v", err)
				}
				status := res.(map[string]string)["status"]
				if deliverable {
					n++
					if status != "sent" {
						t.Fatalf("send to bound chat: %v", res)
					}
				} else if status != "dropped" {
					t.Fatalf("send on=%v bound=%q target=%q: %v, want dropped", on, bound, target, res)
				}
			}
			if got := len(calls()); got != n {
				t.Fatalf("lark-cli called %d times, want %d (on=%v bound=%q target=%q)", got, n, on, bound, target)
			}
		}
	})
}

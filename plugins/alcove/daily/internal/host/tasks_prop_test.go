package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"pgregory.net/rapid"
)

type engineCall struct{}

// fakeTaskAlcove is Alcove's side of local tasks: StartTask waits to be
// answered; PromptTask and CancelTask fail as drawn when the engine's call
// makes them (cancels from the host's own retry loop succeed).
type fakeTaskAlcove struct {
	mu          sync.Mutex
	started     chan struct{}
	answer      chan struct{}
	answered    sync.Once
	promptFails []bool
	cancelFails []bool
	delays      []time.Duration
	nPrompt     int
	nCancel     int
	log         []string       // prompt+/prompt-/cancel events, in order
	inFlight    int            // prompts under way
	delivered   map[string]int // text → successful prompts
	cancelled   bool           // a cancel succeeded
	violations  []string
}

func (f *fakeTaskAlcove) start(ctx context.Context, req TaskRequest) (TaskStart, error) {
	f.started <- struct{}{}
	// Answered even when the question was withdrawn meanwhile: the person
	// may have accepted just before.
	<-f.answer
	return TaskStart{Accepted: true, Workspace: "w", Name: "ws", Session: "s-" + req.ID}, nil
}

func (f *fakeTaskAlcove) prompt(ctx context.Context, ws, sid, text string) error {
	f.mu.Lock()
	i := f.nPrompt
	f.nPrompt++
	if f.cancelled {
		f.violations = append(f.violations, "prompt "+text+" after the session was cancelled")
	}
	f.inFlight++
	f.log = append(f.log, "prompt+"+text)
	var d time.Duration
	if i < len(f.delays) {
		d = f.delays[i]
	}
	f.mu.Unlock()
	time.Sleep(d)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.inFlight--
	f.log = append(f.log, "prompt-"+text)
	if i < len(f.promptFails) && f.promptFails[i] {
		return errors.New("session busy")
	}
	f.delivered[text]++
	return nil
}

func (f *fakeTaskAlcove) cancel(ctx context.Context, ws, sid string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.log = append(f.log, "cancel")
	if f.inFlight > 0 {
		f.violations = append(f.violations, "cancel while a prompt was under way")
	}
	if ctx.Value(engineCall{}) != nil {
		i := f.nCancel
		f.nCancel++
		if i < len(f.cancelFails) && f.cancelFails[i] {
			return errors.New("alcove unavailable")
		}
	}
	f.cancelled = true
	return nil
}

// [N12 2e695b4 201bab0 cbcb7cd d99b531] [N13 2e695b4] [N14 cbcb7cd] Local
// tasks against random Alcove failures and interleavings: a task.input is
// prompted once per inputId and fails (rather than "not delivered") when the
// prompt did; a task.stop of a running task fails until its session is
// cancelled, so the engine's retry cancels it; a session that starts after
// the stop is cancelled anyway; and a cancel never overlaps a follow-up
// under way, nor is a follow-up prompted after the cancel.
func TestProp_LocalTaskInputsAndStops(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		f := &fakeTaskAlcove{started: make(chan struct{}, 1), answer: make(chan struct{}), delivered: map[string]int{},
			promptFails: rapid.SliceOfN(rapid.Bool(), 12, 12).Draw(t, "promptFails"),
			cancelFails: rapid.SliceOfN(rapid.Bool(), 6, 6).Draw(t, "cancelFails"),
			delays:      rapid.SliceOfN(rapid.Map(rapid.IntRange(0, 3), func(n int) time.Duration { return time.Duration(n) * time.Millisecond }), 12, 12).Draw(t, "promptDelays")}
		stopEarly := rapid.IntRange(0, 3).Draw(t, "stopWhileAsking") == 0
		type step struct {
			op, input string
			together  bool
		}
		var steps []step
		for i, n := 0, rapid.IntRange(1, 10).Draw(t, "steps"); i < n; i++ {
			steps = append(steps, step{
				op:       rapid.SampledFrom([]string{"input", "input", "input", "stop"}).Draw(t, "op"),
				input:    rapid.SampledFrom([]string{"i1", "i2", "i3"}).Draw(t, "inputId"),
				together: rapid.IntRange(0, 2).Draw(t, "withStop") == 0,
			})
		}

		h := newPropHostWith(t, func(c *Config) { c.StartTask, c.PromptTask, c.CancelTask = f.start, f.prompt, f.cancel })
		defer h.Close()
		defer f.answered.Do(func() { close(f.answer) })
		ctx := context.WithValue(context.Background(), engineCall{}, true)
		state := func() string {
			h.mu.Lock()
			defer h.mu.Unlock()
			return h.st.Tasks["T"].State
		}
		cancelled := func() bool {
			f.mu.Lock()
			defer f.mu.Unlock()
			return f.cancelled
		}
		waitFor := func(what string, ok func() bool) {
			for deadline := time.Now().Add(3 * time.Second); !ok(); time.Sleep(time.Millisecond) {
				if time.Now().After(deadline) {
					t.Fatalf("timed out waiting for %s", what)
				}
			}
		}
		if res, err := h.launch(json.RawMessage(`{"taskId":"T","ticketId":"K","prompt":"do it"}`)); err != nil || !strings.Contains(fmt.Sprint(res), "true") {
			t.Fatalf("launch: %v %v", res, err)
		}
		<-f.started
		input := func(id string) (bool, error) {
			raw, _ := json.Marshal(map[string]string{"taskId": "T", "inputId": id, "text": id})
			res, err := h.input(ctx, raw)
			if err != nil {
				return false, err
			}
			return res.(map[string]bool)["delivered"], nil
		}
		stop := func() error {
			_, err := h.stop(ctx, json.RawMessage(`{"taskId":"T","reason":"done"}`))
			return err
		}
		if stopEarly {
			if err := stop(); err != nil {
				t.Fatalf("stop while asking: %v", err)
			}
			f.answered.Do(func() { close(f.answer) })
			waitFor("the session started after the stop to be cancelled", cancelled)
			return
		}
		f.answered.Do(func() { close(f.answer) })
		waitFor("the task to run", func() bool { return state() == "running" })

		stopped := false // a stop returned ok
		issued := false  // a stop was made (the task is stopped, cancelled or not)
		for _, s := range steps {
			if s.op == "stop" {
				issued = true
				err := stop()
				f.mu.Lock()
				c := f.cancelled
				f.mu.Unlock()
				if err == nil {
					stopped = true
					if !c {
						t.Fatalf("task.stop ok but the session was never cancelled")
					}
				}
				continue
			}
			var stopErr error
			var wg sync.WaitGroup
			if s.together {
				issued = true
				wg.Add(1)
				go func() { defer wg.Done(); stopErr = stop() }()
			}
			f.mu.Lock()
			before := f.nPrompt
			had := f.delivered[s.input]
			f.mu.Unlock()
			delivered, err := input(s.input)
			wg.Wait()
			f.mu.Lock()
			after := f.nPrompt
			now := f.delivered[s.input]
			f.mu.Unlock()
			switch {
			case had > 0 && (after != before || err != nil || !delivered):
				t.Fatalf("resent input %s: prompted again (%d→%d) or not acknowledged (%v %v)", s.input, before, after, delivered, err)
			case err != nil && now != had:
				t.Fatalf("input %s failed although the prompt went through", s.input)
			case err == nil && delivered && had == 0 && now == 0:
				t.Fatalf("input %s acknowledged as delivered but never prompted", s.input)
			case err == nil && !delivered && after != before:
				t.Fatalf("input %s reported not delivered after prompting", s.input)
			case err == nil && !delivered && !issued:
				t.Fatalf("input %s to a running task reported not delivered (prompt failed?)", s.input)
			}
			if s.together && stopErr == nil {
				stopped = true
			}
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		for text, n := range f.delivered {
			if n > 1 {
				t.Fatalf("input %s prompted %d times", text, n)
			}
		}
		if len(f.violations) > 0 {
			t.Fatalf("%v; events %v", f.violations, f.log)
		}
		if stopped && !f.cancelled {
			t.Fatalf("stopped but never cancelled")
		}
	})
}

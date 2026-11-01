package host

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

// StateFile is the host's own state in the bot workspace, next to the
// engine's SQLite. The host never reads the engine's files.
const StateFile = "alcove-daily-host.json"

// keep is how long dedup entries (inputs, fired occurrences, answered cards)
// are remembered.
const keep = 30 * 24 * time.Hour

type card struct {
	TicketID string          `json:"ticketId,omitempty"`
	Text     string          `json:"text"`
	Channel  json.RawMessage `json:"channel"`
	Actions  []MessageAction `json:"actions"`
	Answered string          `json:"answered,omitempty"` // action id
	At       time.Time       `json:"at"`
}

type state struct {
	// Backlog holds Triggers the engine has not stored yet, in order.
	Backlog []Trigger `json:"backlog"`
	// Fired holds schedule.fired notices the engine has not acknowledged.
	Fired     []Fired              `json:"fired"`
	Schedules map[string]Schedule  `json:"schedules"`
	Ledger    map[string]time.Time `json:"ledger"` // "id@at" → when fired
	Inputs    map[string]time.Time `json:"inputs"` // inbox input id → when received
	Cards     map[string]*card     `json:"cards"`  // outbox message id → card with actions
	// Notices are reminders fired but not yet shown; retried until
	// inbox.post succeeds, under the same item id.
	Notices []notice `json:"notices"`
	// OrgTurns are org turns not yet reported done to cloister.
	OrgTurns map[string]*orgTurn `json:"orgTurns,omitempty"`
	// OrgReplyPending is set when the engine exited with replies still in its
	// Outbox while org turns were open: the engine is started again to send
	// them once the org link is up.
	OrgReplyPending bool `json:"orgReplyPending,omitempty"`
}

type notice struct {
	ID   string    `json:"id"`
	Text string    `json:"text"`
	TS   time.Time `json:"ts"`
	// Channel is set for a reminder asked for in an org conversation: it
	// goes back there over the org link, never to the personal view.
	Channel json.RawMessage `json:"channel,omitempty"`
}

func newState() *state {
	return &state{Schedules: map[string]Schedule{}, Ledger: map[string]time.Time{}, Inputs: map[string]time.Time{}, Cards: map[string]*card{}, OrgTurns: map[string]*orgTurn{}}
}

func loadState(dir string) (*state, error) {
	s := newState()
	b, err := os.ReadFile(filepath.Join(dir, StateFile))
	if errors.Is(err, fs.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, s); err != nil {
		return nil, err
	}
	if s.Schedules == nil {
		s.Schedules = map[string]Schedule{}
	}
	if s.Ledger == nil {
		s.Ledger = map[string]time.Time{}
	}
	if s.Inputs == nil {
		s.Inputs = map[string]time.Time{}
	}
	if s.Cards == nil {
		s.Cards = map[string]*card{}
	}
	if s.OrgTurns == nil {
		s.OrgTurns = map[string]*orgTurn{}
	}
	return s, nil
}

// save writes atomically: a temp file renamed over the old one.
func (s *state) save(dir string, now time.Time) error {
	// Occurrences the engine has not acknowledged keep their entry: its next
	// schedule.sync still lists them and must not re-arm them.
	pending := map[string]bool{}
	for _, f := range s.Fired {
		if at, err := time.Parse(time.RFC3339Nano, f.At); err == nil {
			pending[occurrence(f.ID, at)] = true
		}
	}
	for k, t := range s.Ledger {
		if !pending[k] && now.Sub(t) > keep {
			delete(s.Ledger, k)
		}
	}
	for k, t := range s.Inputs {
		if now.Sub(t) > keep {
			delete(s.Inputs, k)
		}
	}
	for k, c := range s.Cards {
		// Unanswered cards stay: their buttons are still live in the view.
		if c.Answered != "" && now.Sub(c.At) > keep {
			delete(s.Cards, k)
		}
	}
	b, err := json.MarshalIndent(s, "", " ")
	if err != nil {
		return err
	}
	tmp := filepath.Join(dir, StateFile+".tmp")
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(dir, StateFile))
}

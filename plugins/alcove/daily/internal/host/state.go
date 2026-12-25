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
	// Settlement "report": the engine asked to hear which button was chosen.
	Settlement string    `json:"settlement,omitempty"`
	At         time.Time `json:"at"`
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
	OrgTurns           map[string]*orgTurn `json:"orgTurns,omitempty"`
	OrgProjectCommands []orgProjectCommand `json:"orgProjectCommands,omitempty"`
	// OrgReplyPending is set when the engine exited with replies still in its
	// Outbox: the engine is started again to send them once the org link is
	// up, or after a while.
	OrgReplyPending bool `json:"orgReplyPending,omitempty"`
	// Turn is the main Session's turn now running (turn.go).
	Turn *openTurn `json:"turn,omitempty"`
	// Memories is the engine's last memory.sync, newest first.
	Memories []Memory `json:"memories,omitempty"`
	// Diary is the engine's last diary.sync, newest day first (memory.go).
	Diary []DiaryDay `json:"diary,omitempty"`
	// Backfill is the conversation view's line for the main Session's
	// first run (memory.go), once the engine reported one.
	Backfill *backfillView `json:"backfill,omitempty"`
	// Removals are schedules and memories the person removed here that the
	// engine has not been told about yet, in order.
	Removals []Removal `json:"removals,omitempty"`
	// Briefing is the daily briefing setting.
	Briefing Briefing `json:"briefing"`
	// Tasks are the engine's local tasks (task.launch), by task id.
	Tasks map[string]*localTask `json:"tasks,omitempty"`
	// TaskEvents are task.update events the engine has not acknowledged.
	TaskEvents []TaskUpdate `json:"taskEvents,omitempty"`
	// TreeTasks are, by top Ticket, the first task whose workspace the
	// person confirmed: the rest of the tree reuses it (ADR 0008), even
	// once that task is gone.
	TreeTasks map[string]string `json:"treeTasks,omitempty"`
	// Settled are clicks the engine asked to hear of (a message with
	// settlement "report") and has not acknowledged. The engine is started
	// for them: a proposed change of settings waits on exactly this.
	Settled []Settled `json:"settled,omitempty"`
	// Todos is the engine's last todo.sync, with the person's changes made
	// here applied until the engine took them.
	Todos []Todo `json:"todos,omitempty"`
	// Reminders are the reminder cards shown, by item id.
	Reminders map[string]*reminder `json:"reminders,omitempty"`
	// Snoozes are reminders put off from their card, by time.
	Snoozes []Snooze `json:"snoozes,omitempty"`
	// Persona is how the person wants the bot to come across; PersonaPending
	// is set while the attached engine has not taken the latest one.
	Persona        Persona `json:"persona"`
	PersonaPending bool    `json:"personaPending,omitempty"`
	// RoomsPending is the room list an attached engine has not taken yet
	// (rooms.changed, T19), an empty one included; nil when it has the
	// current one. A hello carries the rooms, so it clears this.
	RoomsPending *[]Room `json:"roomsPending,omitempty"`
	// SoulSeeded was set once DefaultSoul was written to bot/SOUL.md
	// (before ADR 0010).
	SoulSeeded bool `json:"soulSeeded,omitempty"`
	// SoulMigrated is set once the old persona was moved into Alcove's
	// SOUL; SoulChoice is the card asking which to keep when both were
	// rewritten (soul.go).
	SoulMigrated bool        `json:"soulMigrated,omitempty"`
	SoulChoice   *soulChoice `json:"soulChoice,omitempty"`
	// SoulHabitsMoved counts the learned habits already appended to
	// Alcove's SOUL, so a retried migration does not add them twice.
	SoulHabitsMoved int `json:"soulHabitsMoved,omitempty"`
	// SoulMigrating is the SOUL the migration is writing, noted down
	// before the write so a retry knows the write as its own.
	SoulMigrating string `json:"soulMigrating,omitempty"`
	// Lark is the Feishu channel (lark.go).
	Lark LarkState            `json:"lark"`
	IM   map[string]imBinding `json:"im,omitempty"`
	// Tidy, TidyLog, Proposals and Declined are tidying while idle
	// (tidy.go): the switches, the recent changes newest first, the skill
	// cards by item id, and the skill names the person said no to.
	Tidy      TidySettings         `json:"tidy"`
	TidyLog   []TidyRecord         `json:"tidyLog,omitempty"`
	Proposals map[string]*Proposal `json:"proposals,omitempty"`
	Declined  []string             `json:"declined,omitempty"`
	// Learn is learning about the person (learn.go).
	Learn LearnState `json:"learn"`
	// OrgItems are what cloister had shown here (org.notify), by its item
	// id (orgitems.go).
	OrgItems map[string]*orgItem `json:"orgItems,omitempty"`
	// OrgPrimary is the last org.primary, kept so that a restart without the
	// org link neither fires what the cloud now fires nor stops firing here.
	// ReplicaOrigin is this device's bot instance, which tags what its engine
	// changes (replica.go); CatchUp is set from becoming primary until the
	// engine replayed what happened elsewhere. Settle is set when an engine
	// stopped before it replayed, until one did (replica.go catchUpLocked).
	OrgMember     string `json:"orgMember,omitempty"`
	OrgPrimary    *bool  `json:"orgPrimary,omitempty"`
	ReplicaOrigin string `json:"replicaOrigin,omitempty"`
	CatchUp       bool   `json:"catchUp,omitempty"`
	Settle        bool   `json:"settle,omitempty"`
	// The board (cards.go): the cards assigned to this host's bot, by card
	// id; their Trigger ids (answers' too) to card ids; thread.stops of
	// their Tickets the engine has not taken; and their states not yet taken
	// by Alcove, by card id.
	BoardCards   map[string]*boardCard `json:"boardCards,omitempty"`
	CardTriggers map[string]string     `json:"cardTriggers,omitempty"`
	// CardRounds is each card Trigger's round (boardCard.Round);
	// CardRoundsUsed the last round of each card pruned from BoardCards, so
	// one that comes back never reuses a Trigger id the engine has.
	CardRoundsUsed map[string]int      `json:"cardRoundsUsed,omitempty"`
	CardRounds     map[string]int      `json:"cardRounds,omitempty"`
	CardStops      []cardStop          `json:"cardStops,omitempty"`
	CardPush       map[string]CardSync `json:"cardPush,omitempty"`
	// TicketModes records how each ticket seen was shown: "panel" (old
	// task panel, including tickets already running before the upgrade) or
	// "card" (cards.adopt). AdoptedTickets holds each adopted ticket's card
	// and acceptance state; AdoptedCards is its card id → ticket id.
	TicketModes    map[string]string         `json:"ticketModes,omitempty"`
	AdoptedTickets map[string]*adoptedTicket `json:"adoptedTickets,omitempty"`
	AdoptedCards   map[string]string         `json:"adoptedCards,omitempty"`
	// PendingAdopts are tickets whose cards.adopt failed temporarily;
	// the pump retries them, keeping the latest ticket.changed snapshot.
	PendingAdopts map[string]*pendingAdopt `json:"pendingAdopts,omitempty"`
	// CardReturns are Index acceptance returns waiting to reach the engine
	// (plan.update acceptance-return); retried until taken or refused.
	CardReturns []CardReturn `json:"cardReturns,omitempty"`
	// CodeCalls are code.start/resume/input/stop calls for the engine's coding
	// tasks it has not answered yet (QueueCode): the organisation Issues the
	// daily plugin hands this bot (ADR 0011 C5).
	CodeCalls []CodeCall `json:"codeCalls,omitempty"`
	// EngineOpen is set from an engine's attach until it exits after
	// engine.idle. Set with no engine attached, the last one went away
	// without going idle (it crashed, or this host stopped under it): only
	// an engine going idle leaves the host a wake-up for the effects it
	// retries later, so it is started again to run them or leave one.
	EngineOpen bool `json:"engineOpen,omitempty"`
}

// CodeCall is one queued code.start, code.resume, code.input or code.stop.
type CodeCall struct {
	ID     string         `json:"id"`
	Method string         `json:"method"`
	Params map[string]any `json:"params"`
}

// Todo is one entry of the engine's todo.sync.
type Todo struct {
	ID     string `json:"id"`
	At     string `json:"at"`
	Text   string `json:"text"`
	Due    string `json:"due,omitempty"`
	Note   string `json:"note,omitempty"`
	DoneAt string `json:"doneAt,omitempty"`
}

// Memory is one entry of the engine's memory.sync.
type Memory struct {
	ID    string `json:"id"`
	At    string `json:"at"`
	Label string `json:"label"`
	Text  string `json:"text"`
	// Pinned (常记), Scope (global or workspace:<id>) and By (who wrote
	// it) come from engines with ADR 0010 I4; older ones send none.
	Pinned bool   `json:"pinned,omitempty"`
	Scope  string `json:"scope,omitempty"`
	By     string `json:"by,omitempty"`
}

// Removal is a change the person made here waiting for the engine:
// schedule.remove, memory.forget, a to-do added, done, reopened or
// removed, a profile entry taken out or brought back, a timed task
// taken from a card, or the day's tidy (tidy.run).
type Removal struct {
	Kind   string          `json:"kind"` // schedule | memory | untidy | todo | done | reopen | add | profile-off | profile-on | automation | tidy | memory-edit | forget-day | personal-history | export
	ID     string          `json:"id"`
	Text   string          `json:"text,omitempty"`   // add, tidy; forget-day queued before params: its cutoff
	Params json.RawMessage `json:"params,omitempty"` // automation: automation.accept's; forget-day: history.forget's
	// Rev counts the changes made to a queued memory-edit after it was
	// queued: one sent at an older Rev is not done when its answer comes.
	Rev int `json:"rev,omitempty"`
	// Sent is whether a memory-edit was ever handed to the engine: its
	// answer may have been lost, so the engine may have written it.
	Sent bool `json:"sent,omitempty"`
}

// Briefing is the daily briefing: at Time ("15:04", local) each day the
// engine is asked for one. Last is the date of the last one asked for.
type Briefing struct {
	On   bool   `json:"on"`
	Time string `json:"time"`
	Last string `json:"last,omitempty"`
}

type notice struct {
	ID   string    `json:"id"`
	Text string    `json:"text"`
	TS   time.Time `json:"ts"`
	// Channel is set for a reminder asked for in an org conversation: it
	// goes back there over the org link, never to the personal view.
	Channel json.RawMessage `json:"channel,omitempty"`
	// Reminder makes it a card with 完成 and the snooze buttons
	// (Reminders[ID]); LarkChat also sends its text to that Feishu chat.
	Reminder bool   `json:"reminder,omitempty"`
	LarkChat string `json:"larkChat,omitempty"`
}

func newState() *state {
	return &state{IM: map[string]imBinding{}, Schedules: map[string]Schedule{}, Ledger: map[string]time.Time{}, Inputs: map[string]time.Time{}, Cards: map[string]*card{}, OrgTurns: map[string]*orgTurn{}, Tasks: map[string]*localTask{}, Reminders: map[string]*reminder{},
		BoardCards: map[string]*boardCard{}, CardTriggers: map[string]string{}, CardRounds: map[string]int{}, CardRoundsUsed: map[string]int{}, CardPush: map[string]CardSync{},
		TicketModes: map[string]string{}, AdoptedTickets: map[string]*adoptedTicket{}, AdoptedCards: map[string]string{},
		PendingAdopts: map[string]*pendingAdopt{}}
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
	if s.IM == nil {
		s.IM = map[string]imBinding{}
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
	for id, turn := range s.OrgTurns {
		if _, applied := s.Inputs[projectAppliedPrefix+id]; !turn.Project && applied {
			// Older Daily wrote Done after thread.stop/thread.closed, before
			// effects and replication drained. Check it again on upgrade.
			turn.Project, turn.Done = true, false
		}
	}
	for _, command := range s.OrgProjectCommands {
		if turn := s.OrgTurns[command.TurnID]; turn != nil {
			turn.Project = true
		}
	}
	if s.Tasks == nil {
		s.Tasks = map[string]*localTask{}
	}
	if s.Reminders == nil {
		s.Reminders = map[string]*reminder{}
	}
	if s.BoardCards == nil {
		s.BoardCards = map[string]*boardCard{}
	}
	if s.CardTriggers == nil {
		s.CardTriggers = map[string]string{}
	}
	if s.CardRounds == nil {
		s.CardRounds = map[string]int{}
	}
	if s.CardRoundsUsed == nil {
		s.CardRoundsUsed = map[string]int{}
	}
	if s.CardPush == nil {
		s.CardPush = map[string]CardSync{}
	}
	if s.TicketModes == nil {
		s.TicketModes = map[string]string{}
	}
	if s.AdoptedTickets == nil {
		s.AdoptedTickets = map[string]*adoptedTicket{}
	}
	if s.AdoptedCards == nil {
		s.AdoptedCards = map[string]string{}
	}
	if s.PendingAdopts == nil {
		s.PendingAdopts = map[string]*pendingAdopt{}
	}
	return s, nil
}

// save writes atomically: a temp file renamed over the old one. It drops
// what has expired first; when the write fails, the dropped entries are put
// back, so a failed save leaves memory as it was (a card answered by the
// change being stored, but older than keep, stays answerable).
func (s *state) save(dir string, now time.Time) (err error) {
	var undo []func()
	defer func() {
		if err != nil {
			for i := len(undo) - 1; i >= 0; i-- {
				undo[i]()
			}
		}
	}()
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
			undo = append(undo, func() { s.Ledger[k] = t })
		}
	}
	for k, t := range s.Inputs {
		if now.Sub(t) > keep {
			delete(s.Inputs, k)
			undo = append(undo, func() { s.Inputs[k] = t })
		}
	}
	for k, t := range s.Tasks {
		// A done task stays idle (it may take a follow-up); after keep
		// with no turn it goes too.
		if (t.finished() || t.State == "idle") && !t.Cancelling && now.Sub(t.At) > keep && now.Sub(t.Last) > keep {
			delete(s.Tasks, k)
			undo = append(undo, func() { s.Tasks[k] = t })
		}
	}
	for k, c := range s.Cards {
		// Unanswered cards stay: their buttons are still live in the view.
		if c.Answered != "" && now.Sub(c.At) > keep {
			delete(s.Cards, k)
			undo = append(undo, func() { s.Cards[k] = c })
		}
	}
	for k, r := range s.Reminders {
		// Like cards: unanswered, its 完成 and snooze buttons are still live.
		if r.Answered != "" && now.Sub(r.At) > keep {
			delete(s.Reminders, k)
			undo = append(undo, func() { s.Reminders[k] = r })
		}
	}
	for k, o := range s.OrgItems {
		// Like cards: one with live buttons stays. The others keep only
		// their id, which org.clear needs to scrub the view, until keep
		// after it was cleared (a failed repost is retried meanwhile).
		switch {
		case !o.Cleared.IsZero():
			if now.Sub(o.Cleared) > keep {
				delete(s.OrgItems, k)
				undo = append(undo, func() { s.OrgItems[k] = o })
			}
		case now.Sub(o.At) <= keep || (o.Answered == "" && len(o.Actions) > 0):
		case o.Text != "" || o.Title != "":
			s.OrgItems[k] = &orgItem{At: o.At, Answered: o.Answered, Bot: o.Bot}
			undo = append(undo, func() { s.OrgItems[k] = o })
		}
	}
	for id, c := range s.BoardCards {
		// A card done with here (taken away, or its Ticket finished) and
		// reported goes after keep, with its Trigger ids; a later answer to
		// it is then refused.
		if (c.Stopped || c.Ended) && now.Sub(c.At) > keep {
			if _, pushing := s.CardPush[id]; pushing {
				continue
			}
			delete(s.BoardCards, id)
			undo = append(undo, func() { s.BoardCards[id] = c })
			prevUsed, hadUsed := s.CardRoundsUsed[id]
			s.CardRoundsUsed[id] = c.Round
			undo = append(undo, func() {
				if hadUsed {
					s.CardRoundsUsed[id] = prevUsed
				} else {
					delete(s.CardRoundsUsed, id)
				}
			})
			for t, cid := range s.CardTriggers {
				if cid == id {
					delete(s.CardTriggers, t)
					undo = append(undo, func() { s.CardTriggers[t] = cid })
					if r, ok := s.CardRounds[t]; ok {
						delete(s.CardRounds, t)
						undo = append(undo, func() { s.CardRounds[t] = r })
					}
				}
			}
		}
	}
	b, err := json.MarshalIndent(s, "", " ")
	if err != nil {
		return err
	}
	tmp := filepath.Join(dir, StateFile+".tmp")
	if err = os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(dir, StateFile))
}

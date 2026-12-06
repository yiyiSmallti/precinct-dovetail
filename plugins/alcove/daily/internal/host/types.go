package host

import "encoding/json"

// Wire types of daily-tools host interface v1 (bundles/daily-tools/
// HOST-INTERFACE.md, section 5). Fields the host does not interpret are kept
// as raw JSON so they pass through unchanged.

// Protocol is the version string the engine sends in host.hello.
const Protocol = "daily-tools-host/1"

// Error codes of the interface (section 6).
const (
	CodeAlreadyAttached  = -32010
	CodeProtocolMismatch = -32011
	CodeUnauthorized     = -32012
	CodeNotReady         = -32013
	CodeRetryLater       = -32020
	CodeUnsupported      = -32021
)

type ThreadRef struct {
	Source string `json:"source"`
	ID     string `json:"id"`
}

type Actor struct {
	Source string `json:"source"`
	ID     string `json:"id"`
	Name   string `json:"name,omitempty"`
}

type ChannelRef struct {
	Source  string            `json:"source"`
	Thread  string            `json:"thread"`
	Address map[string]string `json:"address"`
}

type Trigger struct {
	ID          string          `json:"id"`
	Source      string          `json:"source"`
	Threads     []ThreadRef     `json:"threads"`
	Actor       json.RawMessage `json:"actor"`
	Human       bool            `json:"human"`
	Addressed   string          `json:"addressed,omitempty"`
	At          string          `json:"at"`
	Text        string          `json:"text"`
	Channel     *ChannelRef     `json:"channel,omitempty"`
	Meta        map[string]any  `json:"meta"`
	Review      bool            `json:"review,omitempty"`
	Deliverable string          `json:"deliverable,omitempty"`
}

type MessageAction struct {
	ID    string `json:"id"`
	Kind  string `json:"kind"` // confirm | reject | later | deeplink
	Label string `json:"label"`
	URL   string `json:"url,omitempty"`
}

type OutboxMessage struct {
	ID       string          `json:"id"`
	Channel  json.RawMessage `json:"channel"`
	Text     string          `json:"text"`
	Kind     string          `json:"kind"`
	TicketID string          `json:"ticketId,omitempty"`
	At       string          `json:"at"`
	Actions  []MessageAction `json:"actions,omitempty"`
	// Settlement "report": tell the engine which button the person chose
	// (action.settled). Honoured for the conversation view (confirmSources).
	Settlement string `json:"settlement,omitempty"`
}

// Settled is one click the engine asked to hear of: action.settled's params.
type Settled struct {
	MessageID string `json:"messageId"`
	ActionID  string `json:"actionId"`
	Kind      string `json:"kind"`
	At        string `json:"at"`
}

type ScheduleAction struct {
	Kind    string          `json:"kind"` // notify | trigger
	Text    string          `json:"text"`
	Channel json.RawMessage `json:"channel,omitempty"`
}

type Schedule struct {
	ID         string          `json:"id"`
	At         string          `json:"at"`
	Recurrence string          `json:"recurrence,omitempty"`
	Timezone   string          `json:"timezone"`
	Action     ScheduleAction  `json:"action"`
	CreatedBy  json.RawMessage `json:"createdBy"`
	Note       string          `json:"note,omitempty"`
}

// Fired is one schedule.fired the engine has not acknowledged yet.
type Fired struct {
	ID string `json:"id"`
	At string `json:"at"`
	// Recurring fired occurrences wake the engine, which computes the next
	// one; one-shot ones wait for the next handshake.
	Recurring bool `json:"recurring,omitempty"`
}

package cloister

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
)

// Event is api#/$defs/server_event. Payload fields stay raw; Data is the
// whole event.
type Event struct {
	ID             string          `json:"id"`
	At             string          `json:"at"`
	Type           string          `json:"type"`
	PolicyVersion  int             `json:"policy_version,omitempty"`
	Instance       *Instance       `json:"instance,omitempty"`
	Turn           *Turn           `json:"turn,omitempty"`
	ProjectCommand *ProjectCommand `json:"project_command,omitempty"`
	Message        json.RawMessage `json:"message,omitempty"`
	DeviceState    string          `json:"device_state,omitempty"`
	Lease          *Lease          `json:"lease,omitempty"`
	TaskEvent      *TaskEvent      `json:"event,omitempty"`
	LocalTask      *LocalTask      `json:"local_task,omitempty"`
	Handover       *Handover       `json:"handover,omitempty"`
	Data           json.RawMessage `json:"-"`
}

// Handover is the bot.handover payload (API 1.6.0): the bot is being moved
// away from this device by a switch made elsewhere, and waits for this
// device to hand it over (Client.HandedOver).
type Handover struct {
	HandoverID string `json:"handover_id"`
	InstanceID string `json:"instance_id"`
}

// LocalTask is the local_task payload (API 1.3.0): the cloud bot asks the
// user's devices to run a task locally. Op is launch (show the
// confirmation card), settled (answered elsewhere or expired), input (a
// follow-up for the running worker) or stop. A launch carries the engine's
// Ticket (1.7.0), for a device that runs the work in the cloud instead.
type LocalTask struct {
	TaskID    string `json:"task_id"`
	Op        string `json:"op"`
	Title     string `json:"title,omitempty"`
	TicketID  string `json:"ticket_id,omitempty"`
	Prompt    string `json:"prompt,omitempty"`
	ExpiresAt string `json:"expires_at,omitempty"`
	State     string `json:"state,omitempty"`
	DeviceID  string `json:"device_id,omitempty"`
	InputID   string `json:"input_id,omitempty"`
	Text      string `json:"text,omitempty"`
	Reason    string `json:"reason,omitempty"`
}

// Turn is the bot.turn payload: triggers for this device to run.
type Turn struct {
	TurnID   string            `json:"turn_id"`
	Triggers []json.RawMessage `json:"triggers"`
}

// ProjectCommand occupies its own ordered bot turn. Params are in the
// engine's wire format, including the dispatch fence and event identity.
type ProjectCommand struct {
	TurnID  string          `json:"turn_id"`
	EventID string          `json:"event_id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

// Stream reads GET /v1/access/stream from lastEventID until the connection
// ends or ctx is done, calling fn for each event in order. connected is
// called once the server answered 200. fn's error ends the stream.
func (c *Client) Stream(ctx context.Context, token, lastEventID string, connected func(), fn func(Event) error) error {
	req, err := http.NewRequestWithContext(ctx, "GET", join(c.AccessURL, "/v1/access/stream"), nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "text/event-stream")
	if lastEventID != "" {
		req.Header.Set("Last-Event-ID", lastEventID)
	}
	hc := c.StreamHTTP
	if hc == nil {
		hc = &http.Client{}
	}
	res, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(res.Body, 1<<16))
		e := &Error{Status: res.StatusCode}
		if json.Unmarshal(b, e) != nil || e.Code == "" {
			e.Code, e.Message = http.StatusText(res.StatusCode), strings.TrimSpace(string(b))
		}
		return e
	}
	if connected != nil {
		connected()
	}
	return readSSE(res.Body, func(data string) error {
		var ev Event
		if json.Unmarshal([]byte(data), &ev) != nil || ev.Type == "" {
			return nil // not an event we understand; consumers ignore unknown data
		}
		ev.Data = json.RawMessage(data)
		return fn(ev)
	})
}

// readSSE splits a text/event-stream into the data of each event. Comments
// (": ping") and other fields are skipped; the event's id is inside data.
func readSSE(r io.Reader, fn func(data string) error) error {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), 16<<20)
	var data []string
	for sc.Scan() {
		line := strings.TrimSuffix(sc.Text(), "\r")
		if line == "" {
			if len(data) > 0 {
				if err := fn(strings.Join(data, "\n")); err != nil {
					return err
				}
				data = data[:0]
			}
			continue
		}
		if strings.HasPrefix(line, "data:") {
			data = append(data, strings.TrimPrefix(strings.TrimPrefix(line, "data:"), " "))
		}
	}
	return sc.Err()
}

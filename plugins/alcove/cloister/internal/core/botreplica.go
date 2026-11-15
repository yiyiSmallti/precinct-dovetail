package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/yiyiSmallti/precinct-dovetail/plugins/alcove/cloister/internal/cloister"
)

// The organisation bot's workspace follows the bot between the cloud and
// this device through the change stream (Cloister API, /v1/sync/bot/changes).
// The daily sidecar's org bot engine pushes the row changes it makes over the
// org link (org.replica.push) and replays the stream when it starts
// (org.replica.pull); this plugin stores and reads them for it. Writing takes
// the bot lease (bot:<org_user_id>), which Cloister hands this device with
// lease.changed when the bot moves here; without it only append-only rows
// are taken, and the rest is logged as not taken.

// botResource is the bot lease's resource; the caller holds mu.
func (c *Core) botResource() string { return "bot:" + c.st.OrgUserID }

// botLeaseChanged follows lease.changed for the bot lease: this device keeps
// the token while it holds the lease.
func (c *Core) botLeaseChanged(l *cloister.Lease) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if l.Resource != c.botResource() {
		return
	}
	mine := l.State == "held" && l.Holder.Kind == "device" && l.Holder.ID == c.st.DeviceID
	switch {
	case mine && l.LeaseToken != "":
		c.st.BotLease = l.LeaseToken
	case !mine:
		c.st.BotLease = ""
	}
	c.save()
}

// renewBotLease keeps the bot lease while this device holds it; one that
// lapsed or moved is forgotten (the bot's primary is Cloister's to say).
func (c *Core) renewBotLease(ctx context.Context) {
	c.mu.Lock()
	res, lt := c.botResource(), c.st.BotLease
	c.mu.Unlock()
	if lt == "" {
		return
	}
	err := c.call(ctx, func(tok string) error {
		_, err := c.client().RenewLease(ctx, tok, res, lt)
		return err
	})
	if cloister.Code(err) == "lease_conflict" || cloister.Status(err) == http.StatusNotFound || cloister.Status(err) == http.StatusConflict {
		c.mu.Lock()
		if c.st.BotLease == lt {
			c.st.BotLease = ""
			c.save()
		}
		c.mu.Unlock()
		c.logf("warn", "the bot lease is no longer this device's: %v", err)
	} else if err != nil {
		c.logf("debug", "renewing %s: %v", res, err)
	}
}

// botActive reports whether this device's bot instance is the active one, as
// the instance list last said.
func (c *Core) botActive() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.st.BotActive
}

// handOverBot has the org bot engine here push what it changed and exit
// before the bot moves to target (an instance id), when it runs here now.
func (c *Core) handOverBot(ctx context.Context, target string) error {
	c.mu.Lock()
	here := c.st.BotActive && target != c.st.InstanceID
	c.mu.Unlock()
	if !here {
		return nil
	}
	fctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := c.link.Flush(fctx); err != nil {
		return fmt.Errorf("本机的组织 bot 还在处理消息，没能把它的数据交给云端（%v），请稍后再切换", err)
	}
	return nil
}

// ReplicaPush is org.replica.push: the engine's changes, tagged with this
// device's bot instance, go into the change stream. What the stream does not
// take was made here while the bot ran elsewhere (this device was offline
// when the bot was moved): it comes back as restore, each record with its
// version in the stream, so the engine puts its copy back to it, and the
// settings page says what was not taken. A device that still runs the bot
// but whose lease ran out meanwhile takes the lease again first.
func (h *linkHandler) ReplicaPush(ctx context.Context, changes []json.RawMessage) ([]json.RawMessage, error) {
	c := (*Core)(h)
	c.mu.Lock()
	origin, lt := c.st.InstanceID, c.st.BotLease
	c.mu.Unlock()
	if origin == "" {
		return nil, errors.New("this device's bot instance is not registered yet")
	}
	wire := make([]cloister.BotChange, 0, len(changes))
	for _, raw := range changes {
		var ch struct {
			Table string          `json:"table"`
			PK    json.RawMessage `json:"pk"`
			Op    string          `json:"op"`
			Row   json.RawMessage `json:"row"`
			At    string          `json:"at"`
		}
		if err := json.Unmarshal(raw, &ch); err != nil || ch.Table == "" || len(ch.PK) == 0 {
			c.logf("warn", "org.replica.push: dropping a malformed change")
			continue
		}
		bc := cloister.BotChange{Table: ch.Table, PK: ch.PK, Op: ch.Op, OriginInstance: origin, At: ch.At}
		if ch.Op != "delete" && len(ch.Row) > 0 && string(ch.Row) != "null" {
			bc.Row = ch.Row
		}
		wire = append(wire, bc)
	}
	if len(wire) == 0 {
		return nil, nil
	}
	push := func(lt string, wire []cloister.BotChange) ([]json.RawMessage, error) {
		var conflicts []json.RawMessage
		err := c.call(ctx, func(tok string) error {
			var err error
			conflicts, err = c.client().PushBotChanges(ctx, tok, lt, wire)
			return err
		})
		return conflicts, err
	}
	conflicts, err := push(lt, wire)
	if err == nil && len(conflicts) > 0 {
		if again := c.retakeBotLease(ctx); again != "" {
			retry := make([]cloister.BotChange, 0, len(conflicts))
			for _, raw := range conflicts {
				var bc cloister.BotChange
				if json.Unmarshal(raw, &bc) == nil {
					retry = append(retry, bc)
				}
			}
			conflicts, err = push(again, retry)
		}
	}
	switch {
	case errors.Is(err, errNotJoined), errors.Is(err, errWiped):
		// The organisation is gone, and its bot with it.
		return nil, nil
	case err != nil:
		return nil, err
	}
	if len(conflicts) == 0 {
		return nil, nil
	}
	restore := make([]json.RawMessage, 0, len(conflicts))
	tables := map[string]int{}
	for _, raw := range conflicts {
		var ch struct {
			Table   string          `json:"table"`
			PK      json.RawMessage `json:"pk"`
			Current json.RawMessage `json:"current"`
		}
		if json.Unmarshal(raw, &ch) != nil || ch.Table == "" || len(ch.PK) == 0 {
			continue
		}
		if len(ch.Current) == 0 {
			ch.Current = json.RawMessage("null")
		}
		tables[ch.Table]++
		out, _ := json.Marshal(map[string]json.RawMessage{"table": json.RawMessage(strconv.Quote(ch.Table)), "pk": ch.PK, "current": ch.Current})
		restore = append(restore, out)
	}
	var parts []string
	for t, n := range tables {
		parts = append(parts, fmt.Sprintf("%s %d", t, n))
	}
	sort.Strings(parts)
	c.logf("warn", "bot workspace changes made here not taken, the bot runs elsewhere (put back to the cloud's version): %s", strings.Join(parts, ", "))
	c.mu.Lock()
	nt := c.st.BotNotTaken
	if nt == nil {
		nt = &NotTaken{Tables: map[string]int{}}
		c.st.BotNotTaken = nt
	}
	nt.At = time.Now()
	for t, n := range tables {
		nt.Tables[t] += n
	}
	c.save()
	c.mu.Unlock()
	go c.refreshUI()
	return restore, nil
}

// retakeBotLease takes the bot lease again for a device that still runs the
// bot but whose lease ran out (it was offline longer than the lease lasts and
// nobody took the bot): its changes are the bot's. The instance list is read
// again first, so a device the bot was taken from does not take the lease back.
// Empty when this device does not run the bot or the lease is someone else's.
func (c *Core) retakeBotLease(ctx context.Context) string {
	if err := c.syncInstances(ctx); err != nil || !c.botActive() {
		return ""
	}
	c.mu.Lock()
	res, dev := c.botResource(), c.st.DeviceID
	c.mu.Unlock()
	var l cloister.Lease
	err := c.call(ctx, func(tok string) error {
		var err error
		l, err = c.client().AcquireLease(ctx, tok, res, dev)
		return err
	})
	if err != nil || l.LeaseToken == "" {
		c.logf("debug", "taking the bot lease again: %v", err)
		return ""
	}
	c.mu.Lock()
	c.st.BotLease = l.LeaseToken
	c.save()
	c.mu.Unlock()
	c.logf("info", "took the bot lease again: it ran out while this device, which runs the bot, was away")
	return l.LeaseToken
}

// NotTaken is what the change stream refused of the org bot's changes made
// here, by table, as of At.
type NotTaken struct {
	At     time.Time      `json:"at"`
	Tables map[string]int `json:"tables"`
}

// ReplicaPull is org.replica.pull.
func (h *linkHandler) ReplicaPull(ctx context.Context, after int64, limit int) ([]json.RawMessage, int64, error) {
	c := (*Core)(h)
	var changes []json.RawMessage
	var last int64
	err := c.call(ctx, func(tok string) error {
		var err error
		changes, last, err = c.client().BotChanges(ctx, tok, after, limit)
		return err
	})
	return changes, last, err
}

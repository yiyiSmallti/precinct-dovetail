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
// are taken, and the rest is logged as not taken. The main Session's
// conversation follows the bot the same way, as one log per bot
// (/v1/sync/bot/log) the engine extends at its length after each turn
// (org.replica.log.push) and adopts when it starts (org.replica.log.pull).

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

// botHandover answers bot.handover: a switch made elsewhere (another device,
// WeCom) is moving the bot away from here and waits for it. The engine here
// pushes what it changed and exits, as before a switch made on this device's
// settings page, and then the bot host is told. Off the event loop: the
// flush takes as long as the engine needs to finish its turn.
func (c *Core) botHandover(h cloister.Handover) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if err := c.handOverBot(ctx, ""); err != nil {
		// Not answering lets the switch go on when the bot host stops
		// waiting; what this engine pushes later loses to the cloud.
		c.logf("warn", "bot.handover %s: %v", h.HandoverID, err)
		return
	}
	err := c.call(ctx, func(tok string) error { return c.client().HandedOver(ctx, tok, h.InstanceID, h.HandoverID) })
	if err != nil {
		c.logf("warn", "bot.handover %s: telling the bot host: %v", h.HandoverID, err)
		return
	}
	c.logf("info", "handed the bot over (%s)", h.HandoverID)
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
	c.spawn(func() { c.refreshUI() })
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

// ReplicaLogPush is org.replica.log.push: the main Session's events made
// here go to the bot's conversation log at offset, with the bot lease, like
// the rows (a device that still runs the bot takes a lapsed lease again).
// Not taken when the log is not offset long (it moved on while the bot ran
// elsewhere: the cloud wins, the engine stops pushing and adopts the log at
// its next start) or when the bot runs elsewhere now. length is -1 when
// unknown.
func (h *linkHandler) ReplicaLogPush(ctx context.Context, offset int64, events []json.RawMessage) (bool, int64, error) {
	c := (*Core)(h)
	c.mu.Lock()
	lt := c.st.BotLease
	c.mu.Unlock()
	push := func(lt string) (int64, error) {
		var length int64
		err := c.call(ctx, func(tok string) error {
			var err error
			length, err = c.client().PushBotLog(ctx, tok, lt, offset, events)
			return err
		})
		return length, err
	}
	length, err := push(lt)
	if cloister.Code(err) == "lease_conflict" {
		again := c.retakeBotLease(ctx)
		if again == "" {
			if c.botActive() {
				// Still this device's bot, but the lease could not be had
				// now: try again later rather than give the log up.
				return false, -1, err
			}
			c.logf("warn", "the bot's conversation made here was not taken: the bot runs elsewhere")
			return false, -1, nil
		}
		length, err = push(again)
	}
	switch {
	case errors.Is(err, errNotJoined), errors.Is(err, errWiped):
		// The organisation is gone, and its bot with it.
		return false, -1, nil
	case cloister.Code(err) == "offset_conflict":
		var cur struct {
			Length *int64 `json:"length"`
		}
		var e *cloister.Error
		if errors.As(err, &e) && json.Unmarshal(e.Current, &cur) == nil && cur.Length != nil {
			length = *cur.Length
		} else {
			length = -1
		}
		c.logf("warn", "the bot's conversation log is %d events long, %d here: the bot ran elsewhere meanwhile, its log wins", length, offset)
		return false, length, nil
	case cloister.Code(err) == "lease_conflict":
		c.logf("warn", "the bot's conversation made here was not taken: the bot runs elsewhere")
		return false, -1, nil
	case err != nil:
		return false, -1, err
	}
	return true, length, nil
}

// ReplicaLogPull is org.replica.log.pull.
func (h *linkHandler) ReplicaLogPull(ctx context.Context, offset int64, limit int) ([]json.RawMessage, int64, error) {
	c := (*Core)(h)
	var events []json.RawMessage
	var length int64
	err := c.call(ctx, func(tok string) error {
		var err error
		events, length, err = c.client().BotLog(ctx, tok, offset, limit)
		return err
	})
	return events, length, err
}

package core

import (
	"context"
	"errors"
	"time"

	alcove "github.com/yiyiSmallti/precinct-dovetail/sdk/alcove-plugin-go"

	"github.com/yiyiSmallti/precinct-dovetail/plugins/alcove/cloister/internal/orglink"
)

// Cloister has no conversation view: the org bot does not talk to the
// person directly. What they should see from the org (bot messages, task
// cards, local task requests, wipes) goes to the daily sidecar over the org
// link (org.notify) and shows in the daily assistant's conversation; a
// click on a card's button comes back as org.action. Notices wait in the
// state until daily took them, the latest per item id.

// Notice is one item waiting for daily, or with Clear the order to clear
// every org item daily shows but the wipe notices (a wipe).
type Notice struct {
	Seq   int64            `json:"seq"`
	Item  alcove.InboxItem `json:"item"`
	Clear bool             `json:"clear,omitempty"`
	// Issue is the organisation Issue a bot message is about, from its
	// meta: daily shows it where that Issue's other notices go.
	Issue *orglink.Issue `json:"issue,omitempty"`
}

// wipePrefix starts the id of a wipe notice: only cloister's own text, so
// it survives a wipe.
const wipePrefix = "wipe-"

// maxNotices caps the queue; the oldest items are dropped first, never a
// clear.
const maxNotices = 200

// noticeRetry is how soon a notice daily refused is offered again.
const noticeRetry = 30 * time.Second

// post queues item for daily, replacing a queued one with the same id.
func (c *Core) post(item alcove.InboxItem) error { return c.postAbout(item, nil) }

// postAbout is post for an item about an organisation Issue.
func (c *Core) postAbout(item alcove.InboxItem, issue *orglink.Issue) error {
	if item.TS == "" {
		item.TS = now()
	}
	c.mu.Lock()
	c.st.NoticeSeq++
	q := c.st.Notices[:0:0]
	for _, n := range c.st.Notices {
		if n.Clear || n.Item.ID != item.ID {
			q = append(q, n)
		}
	}
	q = append(q, Notice{Seq: c.st.NoticeSeq, Item: item, Issue: issue})
	if over := len(q) - maxNotices; over > 0 {
		trimmed := q[:0:0]
		for _, n := range q {
			if over > 0 && !n.Clear {
				over--
				continue
			}
			trimmed = append(trimmed, n)
		}
		q = trimmed
	}
	c.st.Notices = q
	err := c.save()
	c.mu.Unlock()
	c.spawn(func() { c.flushNotices() })
	return err
}

// flushNotices hands the queued notices to daily in order. It stops at the
// first failure: the next post, or the link connecting, starts it again.
func (c *Core) flushNotices() {
	c.noticeMu.Lock()
	defer c.noticeMu.Unlock()
	for {
		c.mu.Lock()
		if len(c.st.Notices) == 0 {
			c.mu.Unlock()
			return
		}
		n := c.st.Notices[0]
		c.mu.Unlock()
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		var err error
		if n.Clear {
			err = c.link.Clear(ctx, wipePrefix)
		} else {
			err = c.link.Notify(ctx, n.Item, n.Issue)
		}
		cancel()
		if err != nil {
			if !errors.Is(err, orglink.ErrNoLink) {
				c.logf("warn", "org.notify %s (clear %v): %v", n.Item.ID, n.Clear, err)
				time.AfterFunc(noticeRetry, func() { c.spawn(c.flushNotices) })
			}
			return
		}
		c.mu.Lock()
		// Replaced meanwhile: the newer one is further back and goes too.
		if len(c.st.Notices) > 0 && c.st.Notices[0].Seq == n.Seq {
			c.st.Notices = c.st.Notices[1:]
			c.save()
		}
		c.mu.Unlock()
	}
}

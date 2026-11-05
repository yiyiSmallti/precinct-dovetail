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

// Notice is one item waiting for daily.
type Notice struct {
	Seq  int64            `json:"seq"`
	Item alcove.InboxItem `json:"item"`
}

// maxNotices caps the queue; the oldest are dropped first.
const maxNotices = 200

// noticeRetry is how soon a notice daily refused is offered again.
const noticeRetry = 30 * time.Second

// post queues item for daily, replacing a queued one with the same id.
func (c *Core) post(item alcove.InboxItem) error {
	if item.TS == "" {
		item.TS = now()
	}
	c.mu.Lock()
	c.st.NoticeSeq++
	q := c.st.Notices[:0:0]
	for _, n := range c.st.Notices {
		if n.Item.ID != item.ID {
			q = append(q, n)
		}
	}
	q = append(q, Notice{Seq: c.st.NoticeSeq, Item: item})
	if len(q) > maxNotices {
		q = q[len(q)-maxNotices:]
	}
	c.st.Notices = q
	err := c.save()
	c.mu.Unlock()
	go c.flushNotices()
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
		err := c.link.Notify(ctx, n.Item)
		cancel()
		if err != nil {
			if !errors.Is(err, orglink.ErrNoLink) {
				c.logf("warn", "org.notify %s: %v", n.Item.ID, err)
				time.AfterFunc(noticeRetry, c.flushNotices)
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

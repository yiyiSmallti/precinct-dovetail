package core

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/yiyiSmallti/precinct-dovetail/plugins/alcove/cloister/internal/cloister"
)

func (h *linkHandler) ProjectTask(ctx context.Context, operation string, params json.RawMessage) (json.RawMessage, error) {
	c := (*Core)(h)
	if !c.botActive() {
		return nil, errNotJoined
	}
	if operation == "issue-create" {
		return c.chatIssue(ctx, params)
	}
	if handled, result, err := c.projectLocal(ctx, operation, params); handled {
		return result, err
	}
	ctx, cancel := c.syncContext(ctx)
	defer cancel()
	var result json.RawMessage
	err := c.call(ctx, func(token string) (err error) {
		if operation == "index-capability" {
			result, err = c.client().IndexCapability(ctx, token, params)
		} else if operation == "issue-draft" {
			err = c.client().ProjectMutation(ctx, token, http.MethodPost, params, &result, "index-drafts")
		} else {
			result, err = c.client().ProjectTask(ctx, token, operation, params)
		}
		return err
	})
	return result, err
}

// Bothost retains every update until the engine acknowledges task.update.
// This fetch can therefore resume after a sidecar restart or a handover.
func (c *Core) runProjectTaskUpdates(ctx context.Context) {
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		wait := c.cfg.ProjectTaskPoll
		c.flushProjectEvents(ctx)
		if c.botActive() && c.link.IsConnected() {
			online, end := c.syncContext(ctx)
			pull, cancel := context.WithTimeout(online, 10*time.Second)
			var updates []json.RawMessage
			err := c.call(pull, func(token string) (err error) {
				updates, err = c.client().ProjectTaskUpdates(pull, token)
				return err
			})
			if err == nil && len(updates) > 0 && pull.Err() == nil && c.botActive() {
				err = c.link.DeliverProjectTaskUpdates(pull, updates)
			}
			cancel()
			end()
			if err != nil {
				wait = 15 * time.Second
				if cloister.Status(err) != http.StatusNotFound && ctx.Err() == nil {
					c.logf("debug", "project task updates: %v", err)
				}
			}
		}
		timer.Reset(wait)
	}
}

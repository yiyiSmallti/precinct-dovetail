package core

// Session layers (Charter ADR 0015): on macOS, Alcove runs each session of
// a non-git org file workspace in its own LayerFS layer and merges what it
// wrote back into the folder at the end of each turn, only while this
// device may write the folder. Write permission is still this plugin's
// lease: the launch hook says read-only (and who holds it) and Alcove keeps
// the merges waiting; once the lease is back and the folder pulled, the
// plugin has Alcove merge them (layers.flush) and syncs the result. Before
// an org workspace folder is deleted, its layers go first (layers.purge).

import (
	"context"
	"errors"
	"fmt"
	"time"

	alcove "github.com/yiyiSmallti/precinct-dovetail/sdk/alcove-plugin-go"
	"github.com/yiyiSmallti/precinct-dovetail/sdk/alcove-plugin-go/jsonrpc"

	"github.com/yiyiSmallti/precinct-dovetail/plugins/alcove/cloister/internal/cloister"
)

// LayersHost is the part of the host API for session layers. An Alcove
// without it (before ADR 0015) leaves these steps out.
type LayersHost interface {
	LayersState(ctx context.Context, workspaceID string) (alcove.LayerState, error)
	LayersFlush(ctx context.Context, workspaceID string) (int, error)
	LayersPurge(ctx context.Context, workspaceID string) error
	LayersSnapshot(ctx context.Context, workspaceID, sessionID string) (alcove.LayerSnapshot, error)
}

func (c *Core) layersHost() LayersHost {
	lh, _ := c.h.(LayersHost)
	return lh
}

// usesLayers reports whether Alcove runs the sessions of workspace id in
// session layers; false when it cannot tell.
func (c *Core) usesLayers(id string) bool {
	lh := c.layersHost()
	if lh == nil {
		return false
	}
	ctx, cancel := context.WithTimeout(c.life(), 5*time.Second)
	defer cancel()
	st, err := lh.LayersState(ctx, id)
	return err == nil && st.Layers
}

// flushLayers has Alcove merge back the session layers that waited for
// write permission; it returns how many merged. A host without layers.flush
// (before ADR 0015, or without the layers service) has nothing to merge. Any
// other failure is returned: the waiting edits are not in the folder, so no
// sync or cloud task may treat it as current. Until a merge succeeds the
// workspace owes one (flushOwed), which the next push retries.
func (c *Core) flushLayers(ctx context.Context, id string) (int, error) {
	lh := c.layersHost()
	if lh == nil {
		return 0, nil
	}
	n, err := lh.LayersFlush(ctx, id)
	if err != nil && (jsonrpc.IsCode(err, jsonrpc.CodeMethodNotFound) || jsonrpc.IsCode(err, alcove.CodeUnavailable)) {
		n, err = 0, nil
	}
	c.mu.Lock()
	if err != nil {
		if c.flushOwed == nil {
			c.flushOwed = map[string]bool{}
		}
		c.flushOwed[id] = true
	} else {
		delete(c.flushOwed, id)
	}
	c.mu.Unlock()
	if err != nil {
		c.logf("warn", "merging the waiting session layers of %s: %v", id, err)
		return 0, fmt.Errorf("合并等待写入权的会话修改：%w", err)
	}
	if n > 0 {
		c.logf("info", "merged %d waiting session layer(s) into %s", n, id)
	}
	return n, nil
}

// pullAndMerge follows getting the lease back: pull what the other holder
// committed, merge the session layers that waited (their merge sees the
// pulled folder, so the next revision's parent is the holder's last one),
// then sync what they wrote. All under syncMu, as one sync: no cloud task
// takes its revision and the lease between the merge and its push.
func (c *Core) pullAndMerge(ctx context.Context, id string) error {
	c.syncMu.Lock()
	defer c.syncMu.Unlock()
	if _, err := c.pullLocked(ctx, id); err != nil {
		return err
	}
	n, err := c.flushSynced(ctx, id)
	if err != nil {
		return err
	}
	if n > 0 {
		if _, err := c.pushLocked(ctx, id); err != nil && !errors.Is(err, errReadOnly) {
			return err
		}
	}
	return nil
}

// flushSynced is flushLayers inside a sync (syncMu held): stopping the
// syncs stops it too.
func (c *Core) flushSynced(ctx context.Context, id string) (int, error) {
	ctx, done := c.syncContext(ctx)
	defer done()
	return c.flushLayers(ctx, id)
}

// purgeLayers has Alcove stop the workspace's sessions and remove its
// session layers before the folder is deleted. A failure is logged only:
// the folder still goes, and Alcove cleans up the rest when the workspace
// is detached.
func (c *Core) purgeLayers(id string) {
	lh := c.layersHost()
	if lh == nil {
		return
	}
	ctx, cancel := context.WithTimeout(c.life(), time.Minute)
	defer cancel()
	if err := lh.LayersPurge(ctx, id); err != nil {
		c.logf("warn", "removing the session layers of %s before deleting it: %v", id, err)
	}
}

// holderNameLocked names who holds a workspace's lease, for the settings
// page and Alcove's 等写入权 line (PRECINCT_LEASE_HOLDER): the device by
// its name when the bot instances list it, a cloud task, or the cloud daily
// assistant. The caller holds mu.
func (c *Core) holderNameLocked(h cloister.Holder) string {
	switch h.Kind {
	case "task":
		return "云端任务"
	case "cloud_bot":
		return "云端日常助手"
	case "device":
		if h.ID != "" && h.ID == c.st.DeviceID {
			return "本机"
		}
		for _, in := range c.instances {
			if in.Kind == "device" && in.DeviceID == h.ID && in.DisplayName != "" {
				return "你的另一台设备「" + in.DisplayName + "」"
			}
		}
		return "你的另一台设备"
	}
	return ""
}

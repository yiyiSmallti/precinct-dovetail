package core

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/yiyiSmallti/precinct-dovetail/plugins/alcove/cloister/internal/cloister"
	alcove "github.com/yiyiSmallti/precinct-dovetail/sdk/alcove-plugin-go"
)

// Backups have a distinct persisted collection: even older plugins must
// never interpret a source directory as a managed replica or a wipe target.
func overlapsFolder(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	if runtime.GOOS == "darwin" || runtime.GOOS == "windows" {
		a, b = strings.ToLower(a), strings.ToLower(b)
	}
	for _, pair := range [][2]string{{a, b}, {b, a}} {
		rel, err := filepath.Rel(pair[0], pair[1])
		if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

func (c *Core) addBackup(ctx context.Context, id, dir, org string) error {
	c.backupMu.Lock()
	defer c.backupMu.Unlock()
	list, err := c.h.WorkspaceList(ctx)
	if err != nil {
		return err
	}
	var ws alcove.Workspace
	for _, x := range list {
		if x.ID == id {
			ws = x
		}
	}
	if id == "" || ws.Dir != dir || dir == "" || (ws.Owner != "" && ws.Owner != "personal") {
		return errors.New("目录归属已改变，请重新选择")
	}
	if err := safeDir(dir); err != nil || privateBackupPath(filepath.Base(dir)) || overlapsFolder(dir, c.cfg.DataDir) {
		return errors.New("请选择专用的本地项目文件夹")
	}
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		return errors.New("本地目录不可用")
	}
	c.mu.Lock()
	ok := org != "" && org == c.st.OrgID && c.st.DeviceState == "approved" && c.st.Backups[id] == nil && c.st.Workspaces[id] == nil && c.st.RepoWorkspaces[id] == nil && c.st.FileWorkspaces[id] == nil
	for _, w := range c.st.Workspaces {
		ok = ok && !overlapsFolder(w.Dir, dir)
	}
	for _, w := range c.st.FileWorkspaces {
		ok = ok && !overlapsFolder(w.Dir, dir)
	}
	for _, w := range c.st.RepoWorkspaces {
		ok = ok && !overlapsFolder(w.Dir, dir)
	}
	for _, path := range c.st.Deleting {
		ok = ok && !overlapsFolder(path, dir)
	}
	c.mu.Unlock()
	if !ok {
		return errors.New("组织授权已变更，或这个文件夹和组织工作区重叠")
	}
	ctx, stop := c.syncContext(ctx)
	defer stop()
	w := &OrgWS{AlcoveID: id, CloudID: randID("ws_"), Name: ws.Name, Dir: dir, DataClass: "internal"}
	if err := c.call(ctx, func(token string) error {
		_, err := c.client().PutWorkspace(ctx, token, w.CloudID, w.Name, w.DataClass)
		return err
	}); err != nil {
		return err
	}
	if err := c.h.WorkspaceAttach(ctx, id); err != nil {
		return err
	}
	c.mu.Lock()
	if c.st.OrgID != org || c.st.DeviceState != "approved" || ctx.Err() != nil {
		c.mu.Unlock()
		c.detach(id)
		return errors.New("组织授权已改变")
	}
	if c.st.Backups == nil {
		c.st.Backups = map[string]*OrgWS{}
	}
	c.st.Backups[id] = w
	if err = c.save(); err != nil {
		delete(c.st.Backups, id)
	}
	c.mu.Unlock()
	if err != nil {
		c.detach(id)
		return err
	}
	return c.backupNow(ctx, id)
}

func (c *Core) autoBackup(id string) {
	c.mu.Lock()
	enabled := c.st.Backups[id] != nil
	c.mu.Unlock()
	if enabled {
		c.spawn(func() {
			ctx, cancel := context.WithTimeout(c.life(), 10*time.Minute)
			defer cancel()
			if err := c.backupNow(ctx, id); err != nil {
				c.logf("warn", "backup %s: %v", id, err)
			}
		})
	}
}

func (c *Core) backupNow(ctx context.Context, id string) (err error) {
	c.syncMu.Lock()
	defer c.syncMu.Unlock()
	ctx, stop := c.syncContext(ctx)
	defer stop()
	c.mu.Lock()
	w := c.st.Backups[id]
	if w == nil || c.st.DeviceState != "approved" {
		c.mu.Unlock()
		return errors.New("组织备份不可用")
	}
	dir, prev, parent, device := w.Dir, w.Files, w.Revision, c.st.DeviceID
	c.mu.Unlock()
	var skipped []string
	defer func() {
		c.mu.Lock()
		if c.st.Backups[id] == w {
			w.Err = ""
			if err != nil {
				w.Err = err.Error()
			} else if len(skipped) > 0 {
				w.Err = fmt.Sprintf("%d 个文件超过 16 MiB，未备份", len(skipped))
			}
			if e := c.save(); err == nil {
				err = e
			}
		}
		c.mu.Unlock()
		c.refreshUI()
	}()
	if real, e := filepath.EvalSymlinks(dir); e != nil || real != dir {
		return errors.New("本地目录已移动或不可用")
	}
	list, e := c.h.WorkspaceList(ctx)
	if e != nil {
		return e
	}
	valid := false
	for _, ws := range list {
		if ws.ID == id && ws.Dir == dir && ws.Owner == PluginName {
			valid = true
		}
	}
	if !valid {
		return errors.New("工作区已移除或目录已变更")
	}
	files, skipped, err := scanFiles(dir, prev, true)
	if err != nil {
		return err
	}
	if parent > 0 && sameFiles(files, prev) {
		return nil
	}
	if err = c.uploadBlobs(ctx, dir, files); err != nil {
		return err
	}
	// A short lease is only needed to append a revision. Never acquire via
	// the replica path, which can pull files or merge layers on lease changes.
	var lease cloister.Lease
	if err = c.call(ctx, func(tok string) error {
		var e error
		lease, e = c.client().AcquireLease(ctx, tok, w.resource(), device)
		return e
	}); err != nil {
		return err
	}
	defer func() {
		if ctx.Err() == nil {
			_ = c.call(ctx, func(tok string) error { return c.client().ReleaseLease(ctx, tok, w.resource(), lease.LeaseToken) })
		}
	}()
	var rev cloister.Revision
	err = c.call(ctx, func(tok string) error {
		var e error
		rev, e = c.client().Commit(ctx, tok, w.CloudID, lease.LeaseToken, parent, entries(files))
		return e
	})
	if cloister.Code(err) == "revision_conflict" {
		return errors.New("云端版本已变更，备份已暂停，本地文件保持不变")
	}
	if err != nil {
		return err
	}
	c.mu.Lock()
	if c.st.Backups[id] == w {
		w.Files, w.Revision = files, rev.Revision
	}
	c.mu.Unlock()
	return nil
}

func privateBackupPath(name string) bool {
	name = strings.ToLower(name)
	switch name {
	case ".git", ".env", ".ssh", ".aws", ".gnupg", ".npmrc", ".netrc", "id_rsa", "id_ed25519":
		return true
	}
	return strings.HasPrefix(name, ".env.") || strings.HasSuffix(name, ".pem") || strings.HasSuffix(name, ".key")
}

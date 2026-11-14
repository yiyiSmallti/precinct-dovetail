package core

// Fetching the member's own data after leaving the organization (Charter
// ADR 0004). When policy says so, Cloister exports the member's
// conversation, reminders and memory before destroying them, and hands the
// export only to a device the departure revoked, against the last refresh
// token of that device. The wipe forgets everything else about the
// membership; it keeps that token, and this file trades it for the export.
//
// The export is written after the departure, so "no export" is first
// answered while it is still being made, and is also the answer when there
// never will be one (policy says destroy; the device was revoked on its
// own). The two cannot be told apart, so the fetch is retried for a while
// and then given up; either way the token leaves the state file.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"time"

	alcove "github.com/yiyiSmallti/precinct-dovetail/sdk/alcove-plugin-go"

	"github.com/yiyiSmallti/precinct-dovetail/plugins/alcove/cloister/internal/cloister"
)

const (
	// exportDirName is the folder in DataDir the exports are saved under,
	// one subfolder per departure.
	exportDirName = "exports"
	exportRecords = "export.json"
	exportArchive = "bot-workspace.tar.gz"
	// exportNoticePrefix starts the id of the notice saying where an
	// export was saved. It is one of the wipe notices: only cloister's own
	// words and a local path, so a later wipe keeps it.
	exportNoticePrefix = wipePrefix + "export-"
	maxExportRetry     = 30 * time.Minute
)

// PendingExport is a departure export this device may still fetch.
type PendingExport struct {
	// Server is the Cloister the membership was in: the person may have
	// pointed the plugin at another one since.
	Server string `json:"server"`
	// Token is that membership's last refresh token. Nothing but the
	// export endpoints takes it any more.
	Token string    `json:"token"`
	Since time.Time `json:"since"`
	// FirstNo is when Cloister first answered that there is nothing to
	// fetch; ExportWindow after it the fetch is given up.
	FirstNo time.Time `json:"first_no,omitempty"`
	// Dir is where the records were saved, once they were; Archive says
	// the bot workspace archive is still owed.
	Dir     string `json:"dir,omitempty"`
	Archive bool   `json:"archive,omitempty"`
}

// keepExport is called by a wipe, with c.mu held, before the state is
// reset: it returns the exports owed after it. Only a device that was in
// the organization has anything there; one still awaiting approval holds a
// refresh token as well, and would ask in vain for days.
func (c *Core) keepExport() []PendingExport {
	owed := c.st.Exports
	if c.st.DeviceState == "approved" && c.st.RefreshToken != "" {
		owed = append(owed, PendingExport{Server: c.st.Server, Token: c.st.RefreshToken, Since: time.Now().UTC()})
	}
	return owed
}

// exportLoop fetches what is owed: at start, after each wipe, and again
// with a growing pause while Cloister has nothing yet.
func (c *Core) exportLoop(ctx context.Context) {
	pause := c.cfg.ExportRetry
	for ctx.Err() == nil {
		if !c.fetchExports(ctx) {
			pause = c.cfg.ExportRetry
			select {
			case <-ctx.Done():
				return
			case <-c.exportKick:
			}
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-c.exportKick:
			pause = c.cfg.ExportRetry
		case <-time.After(pause):
			if pause *= 2; pause > maxExportRetry {
				pause = maxExportRetry
			}
		}
	}
}

// fetchExports tries every export owed once and reports whether any still
// is. Only exportLoop calls it, so there is one fetch at a time.
func (c *Core) fetchExports(ctx context.Context) bool {
	c.mu.Lock()
	owed := append([]PendingExport(nil), c.st.Exports...)
	c.mu.Unlock()
	for _, p := range owed {
		if ctx.Err() != nil {
			break
		}
		c.fetchExport(ctx, p)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.st.Exports) > 0
}

// setExport replaces the entry for p's token (nil: removes it) and saves.
func (c *Core) setExport(p PendingExport, with *PendingExport) {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []PendingExport
	for _, e := range c.st.Exports {
		switch {
		case e.Token != p.Token || e.Server != p.Server:
			out = append(out, e)
		case with != nil:
			out = append(out, *with)
		}
	}
	c.st.Exports = out
	c.save()
}

// nothingThere handles a "no export" answer: the first one starts the
// window, one after the window ends the fetch. It reports whether p is
// still owed.
func (c *Core) nothingThere(p *PendingExport) bool {
	if p.FirstNo.IsZero() {
		p.FirstNo = time.Now().UTC()
		c.setExport(*p, p)
		return true
	}
	return time.Since(p.FirstNo) <= c.cfg.ExportWindow
}

func (c *Core) fetchExport(ctx context.Context, p PendingExport) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	cl := &cloister.Client{AccessURL: p.Server, HTTP: c.cfg.HTTP, StreamHTTP: c.cfg.HTTP}
	if p.Dir == "" {
		root := filepath.Join(c.cfg.DataDir, exportDirName)
		if err := os.MkdirAll(root, 0o700); err != nil {
			c.logf("error", "leave export: %v", err)
			return
		}
		tmp, err := download(root, func(f *os.File) error { return cl.Export(ctx, p.Token, f) })
		switch {
		case cloister.Status(err) == http.StatusNotFound:
			if !c.nothingThere(&p) {
				c.setExport(p, nil)
				c.logf("info", "leave export: Cloister has none for this device; no longer asking")
			}
			return
		case cloister.Status(err) == http.StatusUnauthorized:
			c.setExport(p, nil)
			c.logf("warn", "leave export: Cloister refused this device's token; nothing fetched")
			return
		case err != nil:
			c.logf("warn", "leave export: %v; will try again", err)
			return
		}
		meta, err := readExportMeta(tmp)
		if err != nil {
			os.Remove(tmp)
			c.logf("warn", "leave export: the answer is not an export (%v); will try again", err)
			return
		}
		dir, err := exportDir(root, meta.CreatedAt)
		if err == nil {
			err = os.Rename(tmp, filepath.Join(dir, exportRecords))
		}
		if err != nil {
			os.Remove(tmp)
			c.logf("error", "leave export: %v; will try again", err)
			return
		}
		// Saved: from here on only the archive can still be owed, and a
		// restart must not fetch the records a second time.
		p.Dir, p.Archive, p.FirstNo = dir, meta.HasWorkspace, time.Time{}
		c.setExport(p, &p)
	}
	archive := false
	if p.Archive {
		tmp, err := download(p.Dir, func(f *os.File) error { return cl.ExportWorkspace(ctx, p.Token, f) })
		switch {
		case cloister.Status(err) == http.StatusNotFound || cloister.Status(err) == http.StatusUnauthorized:
			// Deleted in Cloister since the records were fetched, or
			// not written yet: ask again for a while, then settle for
			// the records.
			if cloister.Status(err) == http.StatusNotFound && c.nothingThere(&p) {
				return
			}
			c.logf("warn", "leave export: the bot workspace archive is not available (%v); keeping the records only", err)
		case err != nil:
			c.logf("warn", "leave export, bot workspace archive: %v; will try again", err)
			return
		default:
			if err := os.Rename(tmp, filepath.Join(p.Dir, exportArchive)); err != nil {
				os.Remove(tmp)
				c.logf("error", "leave export: %v; will try again", err)
				return
			}
			archive = true
		}
	}
	c.setExport(p, nil)
	text := fmt.Sprintf("你退出组织时，组织按策略为你保留了一份个人数据（和 bot 的对话、提醒与记忆），已取回到本机：%s。其中 %s 是这些记录", p.Dir, exportRecords)
	if archive {
		text += fmt.Sprintf("，%s 是 bot 的工作区", exportArchive)
	}
	text += "。组织那边的副本要由管理员删除。"
	c.post(alcove.InboxItem{ID: fmt.Sprintf("%s%d", exportNoticePrefix, time.Now().UnixNano()), Kind: "message", Text: text})
	c.logf("info", "leave export saved to %s", p.Dir)
}

// download writes what fill produces to a temporary file in dir and
// returns its name; a failed download leaves nothing behind. The file is
// only readable by the person (os.CreateTemp makes it 0600).
func download(dir string, fill func(*os.File) error) (string, error) {
	f, err := os.CreateTemp(dir, ".part-*")
	if err != nil {
		return "", err
	}
	err = fill(f)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(f.Name())
		return "", err
	}
	return f.Name(), nil
}

// readExportMeta reads what the plugin needs to know of an export. A
// download that was cut short does not parse.
func readExportMeta(path string) (cloister.LeaveExport, error) {
	var m cloister.LeaveExport
	f, err := os.Open(path)
	if err != nil {
		return m, err
	}
	defer f.Close()
	if err := json.NewDecoder(f).Decode(&m); err != nil {
		return m, err
	}
	if m.OrgUserID == "" {
		return m, fmt.Errorf("no org_user_id in it")
	}
	return m, nil
}

// exportDir makes the folder for one departure's export, named after when
// Cloister wrote it, without touching an earlier one.
func exportDir(root, createdAt string) (string, error) {
	at, err := time.Parse(time.RFC3339, createdAt)
	if err != nil {
		at = time.Now()
	}
	name := at.UTC().Format("20060102-150405")
	for i := 1; ; i++ {
		dir := filepath.Join(root, name)
		if i > 1 {
			dir = fmt.Sprintf("%s-%d", dir, i)
		}
		err := os.Mkdir(dir, 0o700)
		if err == nil || !os.IsExist(err) {
			return dir, err
		}
	}
}

package core

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	alcove "github.com/yiyiSmallti/precinct-dovetail/sdk/alcove-plugin-go"

	"github.com/yiyiSmallti/precinct-dovetail/plugins/alcove/cloister/internal/cloister"
	"github.com/yiyiSmallti/precinct-dovetail/plugins/alcove/cloister/internal/sessup"
)

// Org workspaces (architecture 4.2 to 4.5): an Alcove workspace the user
// marks as the org's is registered with Cloister (sync), written by one
// holder at a time (the workspace lease), pushed and pulled as revisions of
// content-addressed files, run locally with a device gateway_token handed
// to dsh through the launch hook, and deleted from this device when the
// membership ends or the workspace key's offline grace runs out.

// OrgWS is one org workspace on this device, by Alcove workspace id.
type OrgWS struct {
	AlcoveID  string `json:"alcove_id"`
	CloudID   string `json:"cloud_id"`
	Name      string `json:"name"`
	Dir       string `json:"dir"`
	DataClass string `json:"data_class"`
	// Revision is the last revision this folder matches (pushed or pulled);
	// Files is that revision as found on disk.
	Revision int                  `json:"revision"`
	Files    map[string]FileState `json:"files,omitempty"`
	// LeaseToken is set while this device holds the workspace lease; Holder
	// is the last holder seen.
	LeaseToken string          `json:"lease_token,omitempty"`
	Holder     cloister.Holder `json:"holder"`
	// Removed: Alcove no longer lists the workspace. The folder stays org
	// data until a wipe; its lease is handed back once it is synced, and
	// not taken again.
	Removed bool `json:"removed,omitempty"`
	// Yielded: the person handed the lease back from here (交出写入权).
	// This device does not take it again on its own until they take it
	// back (取回写入权), or Cloister hands it to this device.
	Yielded bool   `json:"yielded,omitempty"`
	Err     string `json:"err,omitempty"`
	// leaseGen is the newest lease generation this device has acted on
	// (from the event stream or an acquire answer). It is not saved: after
	// a restart nothing older is still on its way.
	leaseGen int
}

// FileState is a synced file as found on disk; ModTime and Size let a scan
// skip hashing files that did not change.
type FileState struct {
	SHA256  string `json:"sha256"`
	Size    int64  `json:"size"`
	Mode    int    `json:"mode"`
	ModTime int64  `json:"mtime"`
}

// MaxSyncFile is the largest file synced (the sync service takes 16 MiB
// bodies); larger files stay local and are reported.
const MaxSyncFile = 16 << 20

var (
	errReadOnly = errors.New("这个组织工作区现在由别处持有（云端任务或另一台设备），本机只读")
	dataClasses = map[string]string{"public": "公开", "internal": "内部", "confidential": "机密"}
)

func (w *OrgWS) resource() string { return "workspace:" + w.CloudID }

func (w *OrgWS) holding() bool { return w.LeaseToken != "" }

// leaseFresh reports whether news of lease generation g is not older than
// what this device has already acted on, and records it; the caller holds
// mu. An acquire answer can arrive after the event stream has already moved
// the lease on (to another device or a cloud task): acting on it would
// make this device writable while someone else holds the workspace.
// Generation 0 (not given) is taken as it comes.
func (w *OrgWS) leaseFresh(g int) bool {
	if g != 0 && g < w.leaseGen {
		return false
	}
	w.leaseGen = max(w.leaseGen, g)
	return true
}

// orgWS finds a workspace by Alcove id or cloud id; the caller holds mu.
func (c *Core) orgWS(id string) *OrgWS {
	if w := c.st.Workspaces[id]; w != nil {
		return w
	}
	for _, w := range c.st.Workspaces {
		if w.CloudID == id {
			return w
		}
	}
	return nil
}

func randID(prefix string) string {
	b := make([]byte, 10)
	rand.Read(b)
	return prefix + hex.EncodeToString(b)
}

// ---------- Alcove workspaces ----------

// loadWorkspaces asks Alcove for its workspaces (workspace.list).
func (c *Core) loadWorkspaces(ctx context.Context) {
	list, err := c.h.WorkspaceList(ctx)
	if err != nil {
		c.logf("warn", "workspace.list: %v", err)
		return
	}
	c.mu.Lock()
	c.known = map[string]alcove.Workspace{}
	for _, w := range list {
		c.known[w.ID] = w
	}
	var attach []string
	for id, w := range c.st.Workspaces {
		aw, ok := c.known[id]
		w.Removed = !ok
		if ok && aw.Owner != PluginName {
			attach = append(attach, id)
		}
	}
	for id, w := range c.st.Backups {
		if aw, ok := c.known[id]; ok && aw.Dir == w.Dir && aw.Owner != PluginName {
			attach = append(attach, id)
		}
	}
	for id := range c.st.RepoWorkspaces {
		if aw, ok := c.known[id]; ok && aw.Owner != PluginName {
			attach = append(attach, id)
		}
	}
	for id := range c.st.FileWorkspaces {
		if aw, ok := c.known[id]; ok && aw.Owner != PluginName {
			attach = append(attach, id)
		}
	}
	var orphans []orgDir
	var stray []string
	for id, dir := range c.st.Deleting {
		// A wipe whose deletion or detach did not finish: delete what is
		// left first, then detach (removeDirs).
		orphans = append(orphans, orgDir{id: id, dir: dir})
	}
	for id, aw := range c.known {
		if aw.Owner == PluginName && c.st.Backups[id] == nil && c.st.Workspaces[id] == nil && c.st.RepoWorkspaces[id] == nil && c.st.FileWorkspaces[id] == nil && c.st.Deleting[id] == "" {
			// Attached but never recorded (marking interrupted): not org
			// data, so it is only detached, never deleted.
			stray = append(stray, id)
		}
	}
	c.save()
	c.mu.Unlock()
	c.detach(stray...)
	for _, id := range attach {
		if err := c.h.WorkspaceAttach(ctx, id); err != nil {
			c.logf("warn", "workspace.attach %s: %v", id, err)
		}
	}
	c.removeDirsAfterSyncs(orphans)
	c.refreshUI()
	c.refreshLocalCards(ctx)
}

// PluginName is this plugin's package name, the owner Alcove records for
// attached workspaces.
const PluginName = "@precinct/cloister"

// detach gives workspaces back to Alcove (workspace.detach); unknown ids
// are a no-op there.
func (c *Core) detach(ids ...string) {
	if len(ids) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for _, id := range ids {
		if err := c.h.WorkspaceDetach(ctx, id); err != nil {
			c.logf("warn", "workspace.detach %s: %v", id, err)
		}
	}
}

// WorkspaceEvent follows Alcove's workspace list; a closed org workspace
// this device holds is pushed.
func (c *Core) WorkspaceEvent(kind string, ws alcove.Workspace) {
	if kind == "idle" {
		c.autoBackup(ws.ID)
		return
	}
	c.mu.Lock()
	if c.known == nil {
		c.known = map[string]alcove.Workspace{}
	}
	switch kind {
	case "removed":
		delete(c.known, ws.ID)
	default:
		c.known[ws.ID] = ws
	}
	w := c.st.Workspaces[ws.ID]
	push, handBack := false, false
	if w != nil {
		w.Removed = kind == "removed"
		if ws.Dir != "" && kind != "removed" {
			w.Dir, w.Name = ws.Dir, ws.Name
		}
		push = kind == "closed" && w.holding()
		handBack = kind == "removed" && w.holding()
		c.save()
	}
	c.mu.Unlock()
	if kind == "closed" {
		c.autoBackup(ws.ID)
	}
	if handBack {
		// Removed from Alcove: what was written here goes up, then the
		// lease goes back, so the workspace is not held by a folder no one
		// opens any more. A failure leaves it to renewAll, which tries again.
		c.spawn(func() {
			ctx, cancel := context.WithTimeout(c.life(), 10*time.Minute)
			defer cancel()
			if err := c.handBack(ctx, ws.ID, false); err != nil {
				c.logf("warn", "handing back the lease of %s after it was removed: %v", ws.Name, err)
			}
		})
	}
	if push {
		c.spawn(func() {
			ctx, cancel := context.WithTimeout(c.life(), 10*time.Minute)
			defer cancel()
			if _, err := c.push(ctx, ws.ID); err != nil {
				c.logf("warn", "syncing %s after it closed: %v", ws.Name, err)
			}
		})
	}
	c.refreshUI()
}

// safeDir refuses folders whose deletion on a wipe would take more than a
// workspace: the home folder, a drive or filesystem root, or a folder
// directly under one.
func safeDir(dir string) error {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	abs = filepath.Clean(abs)
	// The folder itself must not be a symlink: the scan would not follow it
	// (an empty manifest), and a wipe would only remove the link.
	if fi, err := os.Lstat(abs); err == nil && fi.Mode()&fs.ModeSymlink != 0 {
		return fmt.Errorf("%s 是符号链接，请直接打开它指向的文件夹再设为组织工作区", abs)
	}
	// Through symlinked ancestors, RemoveAll reaches the real folder: check
	// that one (and the real home).
	if r, err := filepath.EvalSymlinks(abs); err == nil {
		abs = r
	}
	home, _ := os.UserHomeDir()
	if r, err := filepath.EvalSymlinks(home); err == nil {
		home = r
	}
	if home != "" && (abs == filepath.Clean(home) || strings.HasPrefix(filepath.Clean(home), abs+string(filepath.Separator))) {
		return fmt.Errorf("%s 是家目录或它的上级，不能设为组织工作区（退出组织时会整个删除）", abs)
	}
	vol := filepath.VolumeName(abs)
	rest := strings.Trim(strings.TrimPrefix(abs, vol), `/\`)
	if rest == "" || !strings.ContainsAny(rest, `/\`) {
		return fmt.Errorf("%s 离磁盘根目录太近，不能设为组织工作区（退出组织时会整个删除）", abs)
	}
	return nil
}

// moveAside renames p to base+ext, or base-2+ext, base-3+ext… so an
// earlier copy (or any existing entry) is never replaced. Files use a hard
// link, which fails instead of replacing; directories check first.
func moveAside(p, base, ext string) error {
	fi, err := os.Lstat(p)
	if err != nil {
		return err
	}
	for i := 1; i < 1000; i++ {
		dst := base + ext
		if i > 1 {
			dst = base + "-" + strconv.Itoa(i) + ext
		}
		if fi.IsDir() {
			if _, err := os.Lstat(dst); err == nil {
				continue
			}
			return os.Rename(p, dst)
		}
		if err := os.Link(p, dst); err != nil {
			if errors.Is(err, fs.ErrExist) {
				continue
			}
			// No hard links here (some filesystems): check, then rename.
			if _, serr := os.Lstat(dst); serr == nil {
				continue
			}
			return os.Rename(p, dst)
		}
		return os.Remove(p)
	}
	return fmt.Errorf("%s: too many local copies", p)
}

// markWorkspace makes an Alcove workspace an org workspace: "new:<class>"
// registers a new one with Cloister, "link:<cloud id>" attaches an existing
// one (pulled into the folder). The workspace lease is taken for this
// device when it is free.
func (c *Core) markWorkspace(ctx context.Context, alcoveID, choice string) error {
	c.backupMu.Lock()
	defer c.backupMu.Unlock()
	c.mu.Lock()
	ws, ok := c.known[alcoveID]
	for _, b := range c.st.Backups {
		if overlapsFolder(b.Dir, ws.Dir) {
			c.mu.Unlock()
			return errors.New("这个文件夹和组织备份文件夹重叠，不能设为组织工作区")
		}
	}
	existing := c.st.Workspaces[alcoveID]
	org := c.st.OrgID
	c.mu.Unlock()
	c.mu.Lock()
	repoWS := c.st.RepoWorkspaces[alcoveID] != nil || c.st.FileWorkspaces[alcoveID] != nil
	c.mu.Unlock()
	if existing != nil || repoWS {
		return nil // org → personal is not allowed (architecture 4.2)
	}
	if !ok {
		return fmt.Errorf("Alcove 里没有工作区 %s", alcoveID)
	}
	if err := safeDir(ws.Dir); err != nil {
		return err
	}
	if repo, ok := strings.CutPrefix(choice, "repo:"); ok {
		return c.markRepo(ctx, ws, repo)
	}
	if project, ok := strings.CutPrefix(choice, "files:"); ok {
		return c.markFiles(ctx, ws, project)
	}
	w := &OrgWS{AlcoveID: alcoveID, Name: ws.Name, Dir: ws.Dir}
	switch {
	case strings.HasPrefix(choice, "new:"):
		w.DataClass, w.CloudID = strings.TrimPrefix(choice, "new:"), randID("ws_")
		if dataClasses[w.DataClass] == "" {
			return fmt.Errorf("未知的数据分级 %s", w.DataClass)
		}
	case strings.HasPrefix(choice, "link:"):
		w.CloudID = strings.TrimPrefix(choice, "link:")
		c.mu.Lock()
		for _, cw := range c.cloudWS {
			if cw.WorkspaceID == w.CloudID {
				w.DataClass = cw.DataClass
			}
		}
		taken := c.orgWS(w.CloudID) != nil
		c.mu.Unlock()
		if w.DataClass == "" {
			return fmt.Errorf("组织 %s 里没有工作区 %s", org, w.CloudID)
		}
		if taken {
			return errors.New("这个组织工作区已经关联到本机的另一个文件夹")
		}
	default:
		return fmt.Errorf("未知的选择 %s", choice)
	}
	// Attach first: from then on Alcove runs the workspace only through
	// this plugin's gateway route, never with the personal key.
	if err := c.h.WorkspaceAttach(ctx, alcoveID); err != nil {
		return fmt.Errorf("让 Alcove 把工作区交给组织网关：%w", err)
	}
	if strings.HasPrefix(choice, "new:") {
		err := c.call(ctx, func(tok string) error {
			_, err := c.client().PutWorkspace(ctx, tok, w.CloudID, w.Name, w.DataClass)
			return err
		})
		if err != nil {
			c.detach(alcoveID)
			return fmt.Errorf("登记组织工作区：%w", err)
		}
	}
	c.mu.Lock()
	if c.st.Workspaces == nil {
		c.st.Workspaces = map[string]*OrgWS{}
	}
	c.st.Workspaces[alcoveID] = w
	delete(c.st.Deleting, alcoveID)
	c.save()
	c.mu.Unlock()
	c.logf("info", "workspace %s (%s) is now org workspace %s (%s)", ws.Name, ws.Dir, w.CloudID, w.DataClass)
	c.syncCloudList(ctx)
	if err := c.ensureLease(ctx, alcoveID); err != nil && !errors.Is(err, errReadOnly) {
		c.setWSErr(alcoveID, err)
	}
	if strings.HasPrefix(choice, "link:") {
		if _, err := c.pull(ctx, alcoveID); err != nil {
			c.setWSErr(alcoveID, err)
			return err
		}
	} else if _, err := c.push(ctx, alcoveID); err != nil && !errors.Is(err, errReadOnly) {
		c.setWSErr(alcoveID, err)
	}
	c.refreshUI()
	return nil
}

func (c *Core) setWSErr(id string, err error) {
	c.mu.Lock()
	if w := c.st.Workspaces[id]; w != nil {
		w.Err = ""
		if err != nil {
			w.Err = err.Error()
		}
		c.save()
	}
	c.mu.Unlock()
	if err != nil {
		c.logf("warn", "org workspace %s: %v", id, err)
	}
	c.refreshUI()
}

// syncCloudList refreshes the user's org workspaces in Cloister (for
// linking one to a folder here).
func (c *Core) syncCloudList(ctx context.Context) {
	var list []cloister.OrgWorkspace
	err := c.call(ctx, func(tok string) error {
		var err error
		list, err = c.client().Workspaces(ctx, tok)
		return err
	})
	if err != nil {
		c.logf("warn", "listing org workspaces: %v", err)
		return
	}
	c.mu.Lock()
	c.cloudWS = list
	c.mu.Unlock()
	c.refreshUI()
}

// ---------- leases ----------

// ensureLease takes the workspace lease for this device unless it holds it
// already. errReadOnly when someone else holds it.
func (c *Core) ensureLease(ctx context.Context, id string) error {
	_, err := c.acquire(ctx, id)
	return err
}

// acquire is ensureLease that also says whether the lease was newly taken
// (someone else may have committed meanwhile: the caller pulls).
func (c *Core) acquire(ctx context.Context, id string) (bool, error) {
	c.mu.Lock()
	w := c.st.Workspaces[id]
	if w == nil {
		c.mu.Unlock()
		return false, fmt.Errorf("没有组织工作区 %s", id)
	}
	if w.holding() {
		c.mu.Unlock()
		return false, nil
	}
	if w.Yielded || w.Removed {
		// Handed back from here, or no longer in Alcove: not taken again
		// on this device's own account.
		c.mu.Unlock()
		return false, errReadOnly
	}
	res, dev := w.resource(), c.st.DeviceID
	c.mu.Unlock()
	var l cloister.Lease
	err := c.call(ctx, func(tok string) error {
		var err error
		l, err = c.client().AcquireLease(ctx, tok, res, dev)
		return err
	})
	if cloister.Code(err) == "lease_conflict" {
		var e *cloister.Error
		errors.As(err, &e)
		var cur cloister.Lease
		if e != nil && len(e.Current) > 0 && jsonUnmarshal(e.Current, &cur) == nil {
			c.mu.Lock()
			if w := c.st.Workspaces[id]; w != nil && w.leaseFresh(cur.Generation) {
				w.Holder = cur.Holder
				c.save()
			}
			c.mu.Unlock()
		}
		c.leaseSettled(id)
		return false, errReadOnly
	}
	if err != nil {
		return false, err
	}
	c.mu.Lock()
	w = c.st.Workspaces[id]
	if w != nil && !w.leaseFresh(l.Generation) {
		// The stream already said where the lease went after this
		// generation: the answer is stale and its token no longer holds.
		holding := w.holding()
		c.mu.Unlock()
		if holding {
			return false, nil
		}
		return false, errReadOnly
	}
	if w != nil {
		w.LeaseToken, w.Holder = l.LeaseToken, l.Holder
		c.save()
	}
	c.mu.Unlock()
	c.leaseSettled(id)
	c.refreshUI()
	return true, nil
}

// launch is what a workspace's runtime was told when it was last started:
// whether the workspace was read-only then. n counts the starts, to tell a
// newer one from the one a restart was about.
type launch struct {
	readOnly bool
	n        int
}

// leaseSettled is called whenever the lease of workspace id may have moved.
// A runtime keeps the access it was started with (it gets the launch hook's
// answer once), so when holding the lease no longer matches what the last
// start was told, Alcove is asked to attach the workspace again, which stops
// its runtime: the next message starts one that asks the hook anew. A turn
// in progress is cut short; while someone else holds the workspace it must
// not go on writing.
//
// The news of one move can come twice (the answer to this device's own
// request and the event on the stream), and whoever comes second refreshes
// the settings page while the restart is still under way. Until it is over
// the page does not call the workspace writable: a message the user sends on
// seeing that would reach the runtime being stopped.
//
// Alcove may fail to stop the runtime. The lease has moved all the same, so
// that is not the end of it: the restart is tried again until it goes
// through, or until there is nothing left to stop.
func (c *Core) leaseSettled(id string) {
	// With session layers a lease move does not touch the runtimes: they
	// write their own layers, and only the merge back waits for the lease
	// (ADR 0015). Stopping them would cut a turn short for nothing.
	if c.usesLayers(id) {
		return
	}
	c.mu.Lock()
	if !c.staleRuntime(id) || c.restarting[id] > 0 {
		// Nothing to stop, or a restart already under way: stopping the
		// runtime once covers every move since it started.
		c.mu.Unlock()
		return
	}
	if c.restarting == nil {
		c.restarting = map[string]int{}
	}
	c.restarting[id] = 1
	c.mu.Unlock()
	if !c.restartRuntime(id) {
		c.spawn(func() { c.retryRestart(id) })
	}
}

// staleRuntime reports whether a runtime was started on workspace id with
// an access that holding the lease no longer matches; the caller holds mu.
func (c *Core) staleRuntime(id string) bool {
	w := c.st.Workspaces[id]
	l, started := c.launched[id]
	return w != nil && started && l.readOnly == w.holding()
}

// restartRuntime has Alcove stop the runtime of workspace id and reports
// whether it did. Only then is the start forgotten and the workspace no
// longer shown as restarting.
func (c *Core) restartRuntime(id string) bool {
	c.mu.Lock()
	was := c.launched[id]
	c.mu.Unlock()
	base := c.ctx
	if base == nil {
		base = context.Background()
	}
	ctx, cancel := context.WithTimeout(base, 30*time.Second)
	defer cancel()
	if err := c.h.WorkspaceAttach(ctx, id); err != nil {
		c.logf("warn", "restarting the runtime of %s after its lease moved: %v (will retry)", id, err)
		return false
	}
	c.mu.Lock()
	// A start that happened while Alcove was stopping the old runtime asked
	// the hook afresh: it stays on record.
	if c.launched[id] == was {
		delete(c.launched, id)
	}
	delete(c.restarting, id)
	// The lease may have moved again while this restart was under way, and
	// that news was not acted on (leaseSettled leaves a workspace alone
	// while it is restarting). The start that stays on record is checked
	// against the lease as it is now, and stopped too if it no longer fits.
	again := c.staleRuntime(id)
	c.mu.Unlock()
	c.refreshUI()
	if again {
		c.leaseSettled(id)
	}
	return true
}

// retryRestart keeps trying a restart that failed, with a growing pause,
// until Alcove stops the runtime, the lease is back where the runtime was
// started (nothing to stop any more), or the plugin stops.
func (c *Core) retryRestart(id string) {
	pause := c.cfg.RestartRetry
	for {
		var done <-chan struct{}
		if c.ctx != nil {
			done = c.ctx.Done()
		}
		select {
		case <-done:
			return
		case <-time.After(pause):
		}
		c.mu.Lock()
		if !c.staleRuntime(id) {
			delete(c.restarting, id)
			c.mu.Unlock()
			c.refreshUI()
			return
		}
		c.mu.Unlock()
		if c.restartRuntime(id) {
			return
		}
		if pause < 30*time.Second {
			pause *= 2
		}
	}
}

// leaseChanged follows lease.changed: the lease came back to this device
// (with its token: pull what the task wrote) or went elsewhere.
func (c *Core) leaseChanged(l *cloister.Lease) {
	if strings.HasPrefix(l.Resource, "bot:") {
		c.botLeaseChanged(l)
		return
	}
	cloudID, ok := strings.CutPrefix(l.Resource, "workspace:")
	if !ok {
		return
	}
	c.mu.Lock()
	w := c.orgWS(cloudID)
	if w == nil || !w.leaseFresh(l.Generation) {
		// Unknown workspace, or news older than what was already acted on.
		c.mu.Unlock()
		return
	}
	mine := l.Holder.Kind == "device" && l.Holder.ID == c.st.DeviceID
	pull := false
	switch {
	case l.State == "held" && mine && l.LeaseToken != "":
		pull = !w.holding() || w.Holder.Kind == "task"
		w.LeaseToken, w.Holder, w.Yielded = l.LeaseToken, l.Holder, false
	case l.State == "held":
		w.LeaseToken, w.Holder = "", l.Holder
	default: // released, expired, reclaimed
		if mine {
			w.LeaseToken = ""
		}
		w.Holder = cloister.Holder{}
	}
	id := w.AlcoveID
	c.save()
	c.mu.Unlock()
	c.leaseSettled(id)
	c.refreshUI()
	if pull {
		c.spawn(func() {
			ctx, cancel := context.WithTimeout(c.life(), 10*time.Minute)
			defer cancel()
			if err := c.pullAndMerge(ctx, id); err != nil {
				c.setWSErr(id, fmt.Errorf("拉取云端结果：%w", err))
			}
		})
	}
}

// pullAndMergeAfterRenew is pullAndMerge for a lease the renewal loop took
// back, bounded like leaseChanged's: a host that never answers layers.flush
// must not hold up Close.
func (c *Core) pullAndMergeAfterRenew(id string) {
	ctx, cancel := context.WithTimeout(c.life(), 10*time.Minute)
	defer cancel()
	if err := c.pullAndMerge(ctx, id); err != nil {
		c.logf("warn", "pulling %s after taking its lease back: %v", id, err)
	}
}

// keepLeases renews held workspace leases, takes free ones back, refreshes
// gateway tokens about to expire and enforces the workspace key's offline
// grace. It runs every LeaseRenew.
func (c *Core) keepLeases(ctx context.Context) {
	for {
		c.checkKeyExpiry()
		c.mu.Lock()
		approved := c.st.DeviceState == "approved"
		ok := approved && len(c.st.Workspaces)+len(c.st.Backups) > 0
		c.mu.Unlock()
		if ok {
			c.renewAll(ctx)
		}
		if approved {
			c.renewBotLease(ctx)
			c.syncClaim(ctx)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(c.cfg.LeaseRenew):
		}
	}
}

func (c *Core) renewAll(ctx context.Context) {
	type item struct{ id, res, tok string }
	c.mu.Lock()
	var items, back []item
	for id, w := range c.st.Workspaces {
		switch {
		case w.holding() && (w.Removed || w.Yielded):
			// Still held although it should go back (the hand-back failed
			// or was cut short): try again.
			back = append(back, item{id, w.resource(), w.LeaseToken})
		case w.Removed || w.Yielded:
			// Not taken again from here.
		default:
			items = append(items, item{id, w.resource(), w.LeaseToken})
		}
	}
	c.mu.Unlock()
	for _, it := range back {
		if err := c.handBack(ctx, it.id, false); err != nil {
			// Not handed back (its edits did not go up, say): kept, and
			// renewed, until they do.
			c.logf("debug", "handing back %s: %v", it.res, err)
			items = append(items, it)
		}
	}
	for _, it := range items {
		if it.tok == "" {
			got, err := c.acquire(ctx, it.id)
			if err != nil && !errors.Is(err, errReadOnly) {
				c.logf("debug", "lease %s: %v", it.res, err)
			}
			if got {
				c.spawn(func() { c.pullAndMergeAfterRenew(it.id) })
			}
			continue
		}
		err := c.call(ctx, func(tok string) error {
			_, err := c.client().RenewLease(ctx, tok, it.res, it.tok)
			return err
		})
		if cloister.Code(err) == "lease_conflict" || cloister.Status(err) == http.StatusNotFound {
			// Expired while offline (or reclaimed): take it again if free.
			c.mu.Lock()
			if w := c.st.Workspaces[it.id]; w != nil && w.LeaseToken == it.tok {
				w.LeaseToken = ""
				c.save()
			}
			c.mu.Unlock()
			c.leaseSettled(it.id)
			got, err := c.acquire(ctx, it.id)
			if err != nil && !errors.Is(err, errReadOnly) {
				c.logf("warn", "lease %s: %v", it.res, err)
			}
			if got {
				c.spawn(func() { c.pullAndMergeAfterRenew(it.id) })
			}
		} else if err != nil {
			c.logf("debug", "renewing %s: %v", it.res, err)
		}
	}
	c.mu.Lock()
	var stale []string
	for cloud, g := range c.gw {
		if time.Until(g.ExpiresAt) < 15*time.Minute {
			stale = append(stale, cloud)
		}
	}
	c.mu.Unlock()
	for _, cloud := range stale {
		c.gatewayToken(ctx, cloud)
	}
}

// ---------- sync ----------

// scan lists dir's regular files (symlinks and special files are skipped),
// reusing prev's digests for files whose size and mtime did not change.
// Files over MaxSyncFile are returned in skipped.
func scan(dir string, prev map[string]FileState) (map[string]FileState, []string, error) {
	return scanFiles(dir, prev, false)
}

func scanFiles(dir string, prev map[string]FileState, backup bool) (map[string]FileState, []string, error) {
	out := map[string]FileState{}
	var skipped []string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if backup && p != dir && privateBackupPath(d.Name()) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() || strings.HasPrefix(d.Name(), tmpPrefix) {
			return nil
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		info, err := d.Info()
		if err != nil {
			return err
		}
		if info.Size() > MaxSyncFile {
			skipped = append(skipped, rel)
			return nil
		}
		mode := 0o644
		if runtime.GOOS != "windows" && info.Mode().Perm()&0o111 != 0 {
			mode = 0o755
		}
		fsx := FileState{Size: info.Size(), Mode: mode, ModTime: info.ModTime().UnixNano()}
		if old, ok := prev[rel]; ok && old.Size == fsx.Size && old.ModTime == fsx.ModTime && old.SHA256 != "" {
			fsx.SHA256 = old.SHA256
		} else if fsx.SHA256, err = hashFile(p); err != nil {
			return err
		}
		out[rel] = fsx
		return nil
	})
	sort.Strings(skipped)
	return out, skipped, err
}

func hashFile(p string) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func sameFiles(a, b map[string]FileState) bool {
	if len(a) != len(b) {
		return false
	}
	for p, x := range a {
		if y, ok := b[p]; !ok || y.SHA256 != x.SHA256 || y.Mode != x.Mode {
			return false
		}
	}
	return true
}

func entries(files map[string]FileState) []cloister.Entry {
	out := make([]cloister.Entry, 0, len(files))
	for p, f := range files {
		out = append(out, cloister.Entry{Path: p, SHA256: f.SHA256, Size: f.Size, Mode: f.Mode})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out
}

// push commits the folder as a new revision when it changed (it needs the
// lease). It returns the revision the folder now matches.
func (c *Core) push(ctx context.Context, id string) (int, error) {
	c.syncMu.Lock()
	defer c.syncMu.Unlock()
	return c.pushLocked(ctx, id)
}

// pushLocked is push with syncMu held. A lease just taken over from
// another holder is preceded by a pull.
func (c *Core) pushLocked(ctx context.Context, id string) (int, error) {
	ctx, done := c.syncContext(ctx)
	defer done()
	got, err := c.acquire(ctx, id)
	if err != nil {
		return 0, err
	}
	if got {
		if _, err := c.pullLocked(ctx, id); err != nil {
			return 0, fmt.Errorf("取得写入权后拉取：%w", err)
		}
	}
	c.mu.Lock()
	owed := c.flushOwed[id]
	c.mu.Unlock()
	if got || owed {
		// The session layers that waited for the lease merge now, so
		// this push takes them along; without them the folder is not
		// what this device wrote, and nothing of it goes up.
		if _, err := c.flushLayers(ctx, id); err != nil {
			return 0, err
		}
	}
	c.mu.Lock()
	w := c.st.Workspaces[id]
	if w == nil {
		c.mu.Unlock()
		return 0, fmt.Errorf("没有组织工作区 %s", id)
	}
	dir, cloud, lease, parent, prev := w.Dir, w.CloudID, w.LeaseToken, w.Revision, w.Files
	c.mu.Unlock()
	files, skipped, err := scan(dir, prev)
	if err != nil {
		return 0, fmt.Errorf("读取 %s：%w", dir, err)
	}
	if len(skipped) > 0 {
		c.logf("warn", "%s: %d file(s) over %d MiB are not synced: %s", dir, len(skipped), MaxSyncFile>>20, strings.Join(skipped, ", "))
	}
	if parent > 0 && sameFiles(files, prev) {
		c.storeFiles(id, files, parent)
		return parent, nil
	}
	if err := c.uploadBlobs(ctx, dir, files); err != nil {
		return 0, err
	}
	var rev cloister.Revision
	err = c.call(ctx, func(tok string) error {
		var err error
		rev, err = c.client().Commit(ctx, tok, cloud, lease, parent, entries(files))
		return err
	})
	switch cloister.Code(err) {
	case "lease_conflict":
		c.mu.Lock()
		if w := c.st.Workspaces[id]; w != nil && w.LeaseToken == lease {
			w.LeaseToken = ""
			c.save()
		}
		c.mu.Unlock()
		c.leaseSettled(id)
		return 0, errReadOnly
	case "revision_conflict":
		return 0, errors.New("云端有本机还没拉取的新版本：先点「同步」拉取，再提交本机修改")
	}
	if err != nil {
		return 0, err
	}
	c.storeFiles(id, files, rev.Revision)
	c.logf("info", "%s: pushed revision %d (%d files)", cloud, rev.Revision, len(files))
	return rev.Revision, nil
}

func (c *Core) storeFiles(id string, files map[string]FileState, rev int) {
	c.mu.Lock()
	if w := c.st.Workspaces[id]; w != nil {
		w.Files, w.Revision, w.Err = files, rev, ""
		c.save()
	}
	c.mu.Unlock()
	c.refreshUI()
}

// uploadBlobs puts the blobs of files, read from dir, that the member's sync
// namespace does not have yet.
func (c *Core) uploadBlobs(ctx context.Context, dir string, files map[string]FileState) error {
	var shas []string
	seen := map[string]bool{}
	for _, f := range files {
		if !seen[f.SHA256] {
			seen[f.SHA256] = true
			shas = append(shas, f.SHA256)
		}
	}
	sort.Strings(shas)
	byHash := map[string]string{}
	for p, f := range files {
		byHash[f.SHA256] = p
	}
	for i := 0; i < len(shas); i += 1000 {
		chunk := shas[i:min(i+1000, len(shas))]
		var missing []string
		if err := c.call(ctx, func(tok string) error {
			var err error
			missing, err = c.client().MissingBlobs(ctx, tok, chunk)
			return err
		}); err != nil {
			return err
		}
		for _, sha := range missing {
			p := byHash[sha]
			b, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(p)))
			if err != nil {
				return err
			}
			if sum := sha256.Sum256(b); hex.EncodeToString(sum[:]) != sha {
				return fmt.Errorf("%s 在同步时被修改了，请稍后再同步", p)
			}
			if err := c.call(ctx, func(tok string) error { return c.client().PutBlob(ctx, tok, sha, b) }); err != nil {
				return fmt.Errorf("上传 %s：%w", p, err)
			}
		}
	}
	return nil
}

// pull brings the folder to the latest revision. A file changed here since
// the last sync is not overwritten: it is kept next to the new one as
// "<name>.本机修改-<time><ext>". It returns the revision the folder matches.
func (c *Core) pull(ctx context.Context, id string) (int, error) {
	c.syncMu.Lock()
	defer c.syncMu.Unlock()
	return c.pullLocked(ctx, id)
}

func (c *Core) pullLocked(ctx context.Context, id string) (int, error) {
	ctx, done := c.syncContext(ctx)
	defer done()
	c.mu.Lock()
	w := c.st.Workspaces[id]
	if w == nil {
		c.mu.Unlock()
		return 0, fmt.Errorf("没有组织工作区 %s", id)
	}
	dir, cloud, have, prev := w.Dir, w.CloudID, w.Revision, w.Files
	c.mu.Unlock()
	var rev cloister.Revision
	err := c.call(ctx, func(tok string) error {
		var err error
		rev, err = c.client().GetRevision(ctx, tok, cloud, 0)
		return err
	})
	if cloister.Status(err) == http.StatusNotFound {
		return have, nil // nothing committed yet
	}
	if err != nil {
		return 0, err
	}
	if rev.Revision <= have {
		return have, nil
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return 0, err
	}
	local, _, err := scan(dir, prev)
	if err != nil {
		return 0, err
	}
	want := map[string]bool{}
	for _, e := range rev.Entries {
		if !filepath.IsLocal(filepath.FromSlash(e.Path)) {
			return 0, fmt.Errorf("revision %d has an unsafe path %q", rev.Revision, e.Path)
		}
		want[e.Path] = true
	}
	stamp := time.Now().Format("20060102-150405")
	keep := func(p string) error { // move a local version aside
		ext := filepath.Ext(p)
		if fi, err := os.Lstat(p); err == nil && fi.IsDir() {
			ext = ""
		}
		return moveAside(p, strings.TrimSuffix(p, ext)+".本机修改-"+stamp, ext)
	}
	// Obsolete files go first (when unchanged here), so a file that became a
	// directory, or the reverse, has room.
	for path, old := range prev {
		if want[path] {
			continue
		}
		p := filepath.Join(dir, filepath.FromSlash(path))
		if cur, ok := local[path]; ok && cur.SHA256 == old.SHA256 && safeTarget(dir, p) == nil {
			// Re-hash right before deleting: an edit since the scan is kept.
			if sha, err := hashFile(p); err == nil && sha == old.SHA256 {
				os.Remove(p)
			}
		}
	}
	for _, e := range rev.Entries {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		p := filepath.Join(dir, filepath.FromSlash(e.Path))
		if err := safeTarget(dir, p); err != nil {
			return 0, err
		}
		cur, scanned := local[e.Path]
		if scanned && cur.SHA256 == e.SHA256 {
			if runtime.GOOS != "windows" && e.Mode != 0 && cur.Mode != e.Mode {
				os.Chmod(p, fs.FileMode(e.Mode))
			}
			continue
		}
		var b []byte
		if err := c.call(ctx, func(tok string) error {
			var err error
			b, err = c.client().GetBlob(ctx, tok, e.SHA256)
			return err
		}); err != nil {
			return 0, fmt.Errorf("下载 %s：%w", e.Path, err)
		}
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		// A file where the path needs a directory is moved aside.
		for a := filepath.Dir(p); a != dir && strings.HasPrefix(a, dir); a = filepath.Dir(a) {
			if fi, err := os.Lstat(a); err == nil && !fi.IsDir() {
				if err := keep(a); err != nil {
					return 0, err
				}
			}
		}
		if fi, err := os.Lstat(p); err == nil {
			switch {
			case fi.IsDir():
				if os.Remove(p) != nil { // not empty
					if err := keep(p); err != nil {
						return 0, err
					}
				}
			default:
				// Checked after the download, so a save made meanwhile is
				// seen: anything but the last synced content (changed here,
				// too large to sync, or there before linking) is kept.
				if h, err := hashFile(p); err != nil || h != prev[e.Path].SHA256 {
					if err := keep(p); err != nil {
						return 0, err
					}
				}
			}
		}
		if err := writeFileAtomic(p, b, e.Mode); err != nil {
			return 0, err
		}
	}
	// The baseline is the revision itself; what is on disk only lends its
	// mtime where the content matches, so an edit made during the pull still
	// shows as a local change.
	after, _, err := scan(dir, nil)
	if err != nil {
		return 0, err
	}
	files := map[string]FileState{}
	for _, e := range rev.Entries {
		f := FileState{SHA256: e.SHA256, Size: e.Size, Mode: 0o644}
		if e.Mode&0o111 != 0 && runtime.GOOS != "windows" {
			f.Mode = 0o755
		}
		if a, ok := after[e.Path]; ok && a.SHA256 == e.SHA256 {
			f.ModTime, f.Mode = a.ModTime, a.Mode
		}
		files[e.Path] = f
	}
	c.storeFiles(id, files, rev.Revision)
	c.logf("info", "%s: pulled revision %d (%d files)", cloud, rev.Revision, len(rev.Entries))
	return rev.Revision, nil
}

// safeTarget refuses a path whose parent directories inside dir include a
// symlink: writing through it could land outside the workspace.
func safeTarget(dir, p string) error {
	rel, err := filepath.Rel(dir, filepath.Dir(p))
	if err != nil || !filepath.IsLocal(rel) && rel != "." {
		return fmt.Errorf("%s is outside the workspace", p)
	}
	cur := dir
	for _, part := range strings.Split(rel, string(filepath.Separator)) {
		if part == "." || part == "" {
			continue
		}
		cur = filepath.Join(cur, part)
		fi, err := os.Lstat(cur)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if fi.Mode()&fs.ModeSymlink != 0 {
			return fmt.Errorf("%s 经过符号链接 %s，不同步", p, cur)
		}
	}
	return nil
}

const tmpPrefix = ".cloister-tmp-"

// writeFileAtomic writes through a uniquely named temporary file in the
// same directory.
func writeFileAtomic(p string, b []byte, mode int) error {
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	perm := fs.FileMode(0o644)
	if mode&0o111 != 0 {
		perm = 0o755
	}
	f, err := os.CreateTemp(filepath.Dir(p), tmpPrefix+"*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, err = f.Write(b)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Chmod(tmp, perm)
	}
	if err == nil {
		err = os.Rename(tmp, p)
	}
	if err != nil {
		os.Remove(tmp)
	}
	return err
}

// syncNow is the settings page's sync button: pull when the folder is
// behind, then push local changes when this device holds the lease.
func (c *Core) syncNow(ctx context.Context, id string) error {
	if err := c.pullAndMerge(ctx, id); err != nil {
		c.setWSErr(id, err)
		return err
	}
	_, err := c.push(ctx, id)
	if errors.Is(err, errReadOnly) {
		err = nil // pulled; nothing of ours to push
	}
	c.setWSErr(id, err)
	return err
}

// ---------- running an org workspace here ----------

// gatewayToken fetches (and caches) a gateway_token for a cloud workspace.
// A device may have joined before its organization enabled the gateway.
// Retry incomplete grants at the next launch without waiting for renewal.
func usableGrant(g cloister.GatewayGrant) bool {
	return strings.TrimSpace(g.GatewayURL) != "" && strings.TrimSpace(g.GatewayToken) != "" && time.Until(g.ExpiresAt) >= 5*time.Minute
}

func (c *Core) gatewayToken(ctx context.Context, cloud string) (cloister.GatewayGrant, error) {
	var g cloister.GatewayGrant
	err := c.call(ctx, func(tok string) error {
		var err error
		if cloud == botGrant {
			g, err = c.client().BotGatewayToken(ctx, tok)
		} else {
			g, err = c.client().GatewayToken(ctx, tok, cloud)
		}
		return err
	})
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.gw == nil {
		c.gw = map[string]cloister.GatewayGrant{}
	}
	if err != nil {
		// A refusal ends the grant; a transient failure keeps the old one
		// cached so renewAll tries again on its next pass.
		if st := cloister.Status(err); st == http.StatusForbidden || st == http.StatusNotFound || st == http.StatusUnauthorized {
			delete(c.gw, cloud)
		}
		return g, err
	}
	c.gw[cloud] = g
	if cloud == botGrant {
		if err := c.writeCred(botGrant, g.GatewayToken); err != nil {
			c.logf("warn", "gateway credential file for the daily bot: %v", err)
		}
	}
	for id, w := range c.st.Backups {
		if w.CloudID == cloud {
			if err := c.writeCred(id, g.GatewayToken); err != nil {
				c.logf("warn", "backup model renewal: %v", err)
			}
		}
	}
	for id, w := range c.st.Workspaces {
		if w.CloudID == cloud {
			if err := c.writeCred(id, g.GatewayToken); err != nil {
				c.logf("warn", "gateway credential file for %s: %v", id, err)
			}
		}
	}
	return g, nil
}

// credDir holds one credential file per org workspace. The launch hook
// passes its path to Alcove (PRECINCT_CREDENTIALS_FILE),
// and the store reloads it on change, so a token renewed here reaches a
// runtime that is already running; the launch env token is the fallback.
func (c *Core) credDir() string { return filepath.Join(c.cfg.DataDir, "gateway") }

func (c *Core) credFile(alcoveID string) string {
	return filepath.Join(c.credDir(), alcoveID+".credentials.yaml")
}

// writeCred writes the dsh-credentials-local document (version 1, refs);
// the caller holds mu.
func (c *Core) writeCred(alcoveID, token string) error {
	if err := os.MkdirAll(c.credDir(), 0o700); err != nil {
		return err
	}
	b, _ := json.Marshal(token) // a JSON string is a valid YAML scalar
	doc := "version: 1\nrefs:\n  " + EnvGatewayTok + ": " + string(b) + "\n"
	f, err := os.CreateTemp(c.credDir(), ".cred-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err := f.Chmod(0o600); err != nil && runtime.GOOS != "windows" {
		f.Close()
		return err
	}
	if _, err := f.WriteString(doc); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), c.credFile(alcoveID))
}

// Environment variables the launch hook passes to Alcove (Dovetail SPEC 3).
const (
	EnvOwner      = "PRECINCT_WORKSPACE_OWNER" // personal | org:<org_id>
	EnvWorkspace  = "PRECINCT_WORKSPACE_ID"
	EnvDataClass  = "PRECINCT_DATA_CLASS"
	EnvGatewayURL = "PRECINCT_GATEWAY_URL"
	EnvGatewayTok = "PRECINCT_GATEWAY_TOKEN"
	EnvCredFile   = "PRECINCT_CREDENTIALS_FILE"
	EnvCloister   = "PRECINCT_CLOISTER_URL"
	EnvReadOnly   = "PRECINCT_READ_ONLY" // "1" while a cloud task or another device holds the lease
	// EnvLeaseHolder says who holds the lease while EnvReadOnly is set:
	// Alcove's session layers show it on the 等写入权 line (ADR 0015).
	EnvLeaseHolder = "PRECINCT_LEASE_HOLDER"
	// EnvPermissionMode is dsh's own variable for the file sandbox's mode
	// (the sdk profile template reads it). "read-only" goes with EnvReadOnly:
	// the runtime can then read the folder and not change it.
	EnvPermissionMode = "DSH_PERMISSION_MODE"
	EnvBlocked        = "PRECINCT_ORG_BLOCKED" // why the org gateway cannot be used
	// EnvPermissionMax is the loosest permission tier executors may run org
	// work at (ADR 0018, policy executors.permission.max); Alcove narrows
	// each task's tier to it.
	EnvPermissionMax = "PRECINCT_PERMISSION_MAX"
	// EnvLayerDeliver tells Alcove that the workspace's session layers are
	// delivered by this plugin and never merged back (ADR 0015 决定 7).
	EnvLayerDeliver = "PRECINCT_LAYER_DELIVER"
)

// LaunchHook answers Alcove before a runtime starts in a workspace. Alcove
// gives hooks 3 s, so a cached token is used when there is one.
func (c *Core) LaunchHook(ctx context.Context, workspaceID string, lookup ...bool) (map[string]string, *alcove.LaunchProvider) {
	c.mu.Lock()
	if c.st.DeviceState == "approved" && (c.st.RepoWorkspaces[workspaceID] != nil || c.st.FileWorkspaces[workspaceID] != nil) {
		file := c.st.FileWorkspaces[workspaceID] != nil
		c.mu.Unlock()
		env, provider := c.repoLaunchHook(ctx)
		if file {
			// A file workspace holds the pulled base of the project's file
			// Issues: their session layers are delivered from, never merged
			// back into it (ADR 0015 决定 7).
			env[EnvLayerDeliver] = "1"
		}
		return env, provider
	}
	w := c.st.Workspaces[workspaceID]
	backup := c.st.Backups[workspaceID]
	if backup != nil {
		w = backup
	}
	if w == nil || c.st.DeviceState != "approved" {
		c.mu.Unlock()
		// An attached workspace without a provider is refused by Alcove
		// (fail closed): e.g. org data left while the device is pending.
		return map[string]string{EnvOwner: "personal"}, nil
	}
	env := map[string]string{EnvOwner: "org:" + c.st.OrgID, EnvWorkspace: w.CloudID, EnvDataClass: w.DataClass, EnvCloister: c.st.Server}
	if c.st.PermissionMax != "" {
		env[EnvPermissionMax] = c.st.PermissionMax
	}
	if backup == nil && !w.holding() {
		env[EnvReadOnly] = "1"
		env[EnvPermissionMode] = "read-only"
		if h := c.holderNameLocked(w.Holder); h != "" {
			env[EnvLeaseHolder] = h
		}
	}
	if c.launched == nil {
		c.launched = map[string]launch{}
	}
	if backup == nil && (len(lookup) == 0 || !lookup[0]) {
		c.launched[workspaceID] = launch{readOnly: !w.holding(), n: c.launched[workspaceID].n + 1}
	}
	g, ok := c.gw[w.CloudID]
	cloud := w.CloudID
	c.mu.Unlock()
	if !ok || !usableGrant(g) {
		tctx, cancel := context.WithTimeout(ctx, 2500*time.Millisecond)
		var err error
		g, err = c.gatewayToken(tctx, cloud)
		cancel()
		if err != nil {
			reason := gatewayErrText(err, "组织策略不允许在本机运行组织工作区")
			env[EnvBlocked] = reason
			c.logf("warn", "launch %s: no gateway token: %v", cloud, err)
			return env, nil // no route: Alcove refuses the launch
		}
	}
	if !usableGrant(g) {
		env[EnvBlocked] = "组织暂不允许在本机运行：组织模型网关还没配好，请重试或联系组织管理员"
		c.logf("warn", "launch %s: incomplete or expiring gateway grant", cloud)
		return env, nil
	}
	env[EnvGatewayTok] = g.GatewayToken
	env[EnvGatewayURL] = g.GatewayURL
	c.mu.Lock()
	err := c.writeCred(workspaceID, g.GatewayToken)
	c.mu.Unlock()
	if err == nil {
		env[EnvCredFile] = c.credFile(workspaceID)
	} else {
		c.logf("warn", "gateway credential file for %s: %v (the launch token is used, no renewal while running)", workspaceID, err)
	}
	return env, &alcove.LaunchProvider{Route: GatewayRoute, Model: GatewayModel}
}

// botGrant keys the daily bot's gateway grant in gw (beside the cloud ids of
// org workspaces) and names its credential file.
const botGrant = "daily-bot"

// DailyPlugin is the plugin whose engine is the member's bot here.
const DailyPlugin = "@precinct/daily"

// BotLaunchHook answers Alcove before the daily plugin starts its engine
// (runtime.ensure, profile daily, cwd its bot workspace). An organisation
// member's bot workspace is the organisation's, so once this device is
// approved the engine runs on the org gateway like an org workspace, and
// otherwise not at all (claim without a route). The organisation's other
// bots on this device (ADR 0012 design 8: the coding bot's organisation
// instance, the bots the organisation distributes) live in folders of
// bot-org/bots/ and are the organisation's the same way. Any other
// runtime, and the engine of someone who is not a member, is not this
// plugin's: no claim.
func (c *Core) BotLaunchHook(ctx context.Context, plugin, profile, cwd string) (map[string]string, *alcove.LaunchProvider, bool) {
	root := filepath.Dir(c.cfg.LinkFile)
	if plugin != DailyPlugin || profile != "daily" || !(sameDir(cwd, root) || orgBotFolder(cwd, root)) {
		return nil, nil, false
	}
	c.mu.Lock()
	if c.st.DeviceState != "approved" {
		c.mu.Unlock()
		return nil, nil, false
	}
	env := map[string]string{EnvOwner: "org:" + c.st.OrgID, EnvDataClass: "internal", EnvCloister: c.st.Server}
	c.mu.Unlock()
	env, route := c.botRoute(ctx, env, "the daily bot")
	return env, route, true
}

// orgBotFolder reports whether cwd is one bot's folder bot-org/bots/<id>.
func orgBotFolder(cwd, root string) bool {
	parent := filepath.Dir(filepath.Clean(cwd))
	return sameDir(parent, filepath.Join(root, "bots")) && !strings.HasPrefix(filepath.Base(cwd), ".")
}

// botRoute puts the member's bot gateway grant into env, or why there is
// none (EnvBlocked, no route): the daily bot's engine, and the repository
// workspaces its code Issues run in, use it.
func (c *Core) botRoute(ctx context.Context, env map[string]string, what string) (map[string]string, *alcove.LaunchProvider) {
	c.mu.Lock()
	g, ok := c.gw[botGrant]
	// Every org launch carries the policy's permission ceiling (ADR 0018).
	if c.st.PermissionMax != "" {
		env[EnvPermissionMax] = c.st.PermissionMax
	}
	c.mu.Unlock()
	if !ok || !usableGrant(g) {
		tctx, cancel := context.WithTimeout(ctx, 2500*time.Millisecond)
		var err error
		g, err = c.gatewayToken(tctx, botGrant)
		cancel()
		if err != nil {
			reason := gatewayErrText(err, "组织策略不允许在本机运行")
			env[EnvBlocked] = reason
			c.logf("warn", "launch of %s: no gateway token: %v", what, err)
			return env, nil
		}
	}
	if !usableGrant(g) {
		env[EnvBlocked] = "组织暂不允许在本机运行：组织模型网关还没配好，请重试或联系组织管理员"
		c.logf("warn", "launch of %s: incomplete or expiring gateway grant", what)
		return env, nil
	}
	env[EnvGatewayTok] = g.GatewayToken
	env[EnvGatewayURL] = g.GatewayURL
	env[EnvCredFile] = c.credFile(botGrant)
	return env, &alcove.LaunchProvider{Route: GatewayRoute, Model: GatewayModel}
}

// sameDir reports whether a and b name the same directory.
func sameDir(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	if filepath.Clean(a) == filepath.Clean(b) {
		return true
	}
	ra, err1 := filepath.EvalSymlinks(a)
	rb, err2 := filepath.EvalSymlinks(b)
	return err1 == nil && err2 == nil && ra == rb
}

// Route and model the launch hook requests for the org gateway.
const (
	GatewayRoute = "precinct-gateway"
	GatewayModel = "auto"
)

// ---------- protection ----------

// checkKeyExpiry deletes the org workspaces when the workspace key's offline
// grace (policy workspaces.local_org_workspace.offline_grace_days) ran out
// without a refresh (architecture 4.4).
func (c *Core) checkKeyExpiry() {
	c.mu.Lock()
	k := c.st.WorkspaceKey
	n := len(c.st.Workspaces) + len(c.st.Backups)
	c.mu.Unlock()
	if k == nil || n == 0 {
		return
	}
	t, err := time.Parse(time.RFC3339, k.NotAfter)
	if err != nil || time.Now().Before(t) {
		return
	}
	c.wipeWorkspaces("本机离线超过组织允许的期限，组织工作区已从本机删除；重新联网后可以从云端拉回。")
}

// orgDir is an org workspace folder to delete; Alcove keeps the workspace
// attached (so it cannot start with the personal key) until it is gone.
type orgDir struct {
	id, dir string
	// sess is the workspace as the session uploader knew it (zero when it
	// uploaded nothing): its last push happens after it left the state.
	sess sessup.Workspace
}

// takeWorkspaces removes the org workspaces from the state and returns their
// folders; the caller holds mu.
func (c *Core) takeWorkspaces() []orgDir {
	var dirs []orgDir
	sess := map[string]sessup.Workspace{}
	for _, w := range c.sessWorkspacesLocked() {
		sess[w.AlcoveID] = w
	}
	for id, w := range c.st.Workspaces {
		dirs = append(dirs, orgDir{id, w.Dir, sess[id]})
		if c.st.Deleting == nil {
			c.st.Deleting = map[string]string{}
		}
		c.st.Deleting[id] = w.Dir
	}
	// Detach backup-only workspaces without ever handing a local path to removal.
	for id := range c.st.Backups {
		dirs = append(dirs, orgDir{id: id})
	}
	c.st.Backups = nil
	// A repository clone attached for code Issues holds org code too.
	for id, w := range c.st.RepoWorkspaces {
		dirs = append(dirs, orgDir{id, w.Dir, sess[id]})
		if c.st.Deleting == nil {
			c.st.Deleting = map[string]string{}
		}
		c.st.Deleting[id] = w.Dir
	}
	// So does a file workspace: a copy of a project workspace.
	for id, w := range c.st.FileWorkspaces {
		dirs = append(dirs, orgDir{id, w.Dir, sess[id]})
		if c.st.Deleting == nil {
			c.st.Deleting = map[string]string{}
		}
		c.st.Deleting[id] = w.Dir
	}
	c.st.Workspaces, c.st.WorkspaceKey, c.st.Tasks = nil, nil, nil
	c.st.RepoWorkspaces, c.st.WantedRepos, c.st.ProjectLocal, c.st.ProjectEvents = nil, nil, nil, nil
	c.st.FileWorkspaces, c.st.WantedFiles = nil, nil
	c.gw = nil
	os.RemoveAll(c.credDir())
	c.stopSyncs()
	return dirs
}

// syncContext ends with ctx or when a wipe stops the syncs in flight.
func (c *Core) syncContext(ctx context.Context) (context.Context, context.CancelFunc) {
	c.mu.Lock()
	sc := c.syncCtx
	c.mu.Unlock()
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(sc, cancel)
	return ctx, func() { stop(); cancel() }
}

// stopSyncs cancels the syncs in flight; the caller holds mu.
func (c *Core) stopSyncs() {
	c.syncCancel()
	c.syncCtx, c.syncCancel = context.WithCancel(context.Background())
}

// removeDirsAfterSyncs deletes the folders once no sync is writing to them
// (stopSyncs made them stop): now when none runs, else when the running one
// returns, which may be the caller's own.
func (c *Core) removeDirsAfterSyncs(dirs []orgDir) {
	if len(dirs) == 0 {
		return
	}
	if c.syncMu.TryLock() {
		defer c.syncMu.Unlock()
		c.removeDirs(dirs)
		return
	}
	c.spawn(func() {
		c.syncMu.Lock()
		defer c.syncMu.Unlock()
		c.removeDirs(dirs)
	})
}

// removeDirs deletes org workspace folders (PRD F4: unreadable once the
// membership ends), then detaches each one that is gone: until then the
// workspace stays attached, and Alcove refuses to start it (this plugin no
// longer gives it a route) rather than run it with the personal key. A
// folder that could not be deleted is retried at the next start.
func (c *Core) removeDirs(dirs []orgDir) {
	var gone []string
	for _, d := range dirs {
		// In order: the conversations' bounded last push, then their
		// upload state (cursor, pending segment) goes (ADR 0013 §5); the
		// session layers (layers.purge, ADR 0015 决定 8); the folder; the
		// detach.
		c.flushSessions(d)
		if d.dir == "" {
			gone = append(gone, d.id)
			continue
		}
		if err := safeDir(d.dir); err != nil {
			c.logf("error", "not deleting %s: %v", d.dir, err)
			continue
		}
		// Sessions stop and their layers (unmerged changes included) go
		// before the folder (ADR 0015 决定 8).
		c.purgeLayers(d.id)
		if err := os.RemoveAll(d.dir); err != nil {
			c.logf("error", "deleting org workspace %s: %v", d.dir, err)
			continue
		}
		c.logf("warn", "org workspace folder %s deleted", d.dir)
		gone = append(gone, d.id)
	}
	if len(gone) > 0 {
		c.spawn(func() {
			c.detach(gone...) // also stops a runtime still open on it
			c.mu.Lock()
			for _, id := range gone {
				delete(c.st.Deleting, id)
			}
			c.save()
			c.mu.Unlock()
		})
	}
}

// wipeWorkspaces deletes the org workspaces but keeps the membership.
func (c *Core) wipeWorkspaces(notice string) {
	c.mu.Lock()
	dirs := c.takeWorkspaces()
	c.save()
	c.mu.Unlock()
	c.removeDirsAfterSyncs(dirs)
	c.post(alcove.InboxItem{ID: fmt.Sprintf("%sws-%d", wipePrefix, time.Now().UnixNano()), Kind: "message", Text: notice})
	c.refreshUI()
}

// gatewayErrText is why a launch got no gateway token, in plain words;
// policy is the reason when the organization's policy refused it.
func gatewayErrText(err error, policy string) string {
	if cloister.Status(err) == http.StatusForbidden {
		return "组织暂不允许在本机运行：" + policy
	}
	return "没拿到组织模型网关的授权。" + orgErrText(err)
}

// syncErrText is a sync's error in words for the settings page: what came
// from the organization service in plain words, the rest (already said in
// Chinese here) as it is.
func syncErrText(err error) string {
	var e *cloister.Error
	if errors.As(err, &e) || unreachable(err) {
		return orgErrText(err)
	}
	return err.Error()
}

// yieldLease is the settings page's 交出写入权: what was written here goes
// up, then the lease is given back so another device or the cloud can
// write; this device is read-only and does not take it again by itself.
func (c *Core) yieldLease(ctx context.Context, id string) error {
	if err := c.handBack(ctx, id, true); err != nil {
		c.logf("warn", "handing back the lease of %s: %v", id, err)
		return err
	}
	c.refreshUI()
	return nil
}

// handBack pushes workspace id, then releases its lease; yield marks it as
// handed back by the person (Yielded). Nothing is released unless the push
// went through: the lease is what lets the edits made here go up later.
func (c *Core) handBack(ctx context.Context, id string, yield bool) error {
	c.syncMu.Lock()
	defer c.syncMu.Unlock()
	c.mu.Lock()
	w := c.st.Workspaces[id]
	if w == nil {
		c.mu.Unlock()
		return fmt.Errorf("没有组织工作区 %s", id)
	}
	holding := w.holding()
	if !holding && yield {
		w.Yielded = true
		c.save()
	}
	c.mu.Unlock()
	if !holding {
		c.refreshUI()
		return nil
	}
	if _, err := c.pushLocked(ctx, id); err != nil && !errors.Is(err, errReadOnly) {
		return fmt.Errorf("没能先把本机的修改同步到组织，写入权还在本机：%s", syncErrText(err))
	}
	c.mu.Lock()
	w = c.st.Workspaces[id]
	if w == nil {
		c.mu.Unlock()
		return nil
	}
	if yield {
		w.Yielded = true
	}
	res, lt := w.resource(), w.LeaseToken
	c.save()
	c.mu.Unlock()
	if lt == "" {
		c.refreshUI()
		return nil // lost meanwhile: nothing left to give back
	}
	err := c.call(ctx, func(tok string) error { return c.client().ReleaseLease(ctx, tok, res, lt) })
	if err != nil && cloister.Code(err) != "lease_conflict" && cloister.Status(err) != http.StatusNotFound {
		c.refreshUI()
		return fmt.Errorf("已同步，但没能交出写入权：%s 联网后会自动再交。", orgErrText(err))
	}
	c.mu.Lock()
	if w := c.st.Workspaces[id]; w != nil && w.LeaseToken == lt {
		w.LeaseToken, w.Holder = "", cloister.Holder{}
		c.save()
	}
	c.mu.Unlock()
	c.leaseSettled(id)
	c.refreshUI()
	return nil
}

// takeLease is 取回写入权: this device takes the lease again when it is
// free and pulls what was committed meanwhile; while someone else holds it,
// this device takes it as soon as it is free (renewAll).
func (c *Core) takeLease(ctx context.Context, id string) error {
	c.mu.Lock()
	w := c.st.Workspaces[id]
	if w == nil {
		c.mu.Unlock()
		return fmt.Errorf("没有组织工作区 %s", id)
	}
	w.Yielded = false
	c.save()
	c.mu.Unlock()
	got, err := c.acquire(ctx, id)
	switch {
	case errors.Is(err, errReadOnly):
		c.mu.Lock()
		who := "别处"
		if w := c.st.Workspaces[id]; w != nil && w.Holder.Kind != "" {
			who = c.holderNameLocked(w.Holder)
		}
		c.mu.Unlock()
		c.refreshUI()
		return fmt.Errorf("写入权现在在%s那里；等它交出后，本机会自动取回", who)
	case err != nil:
		c.logf("warn", "taking back the lease of %s: %v", id, err)
		c.refreshUI()
		return errors.New("没能取回写入权：" + orgErrText(err))
	}
	if got {
		if err := c.pullAndMerge(ctx, id); err != nil {
			c.setWSErr(id, err)
			return err
		}
	}
	c.refreshUI()
	return nil
}

// releaseLeases gives back the leases this device holds (before leaving).
func (c *Core) releaseLeases(ctx context.Context) {
	c.mu.Lock()
	held := map[string]string{}
	for _, w := range c.st.Workspaces {
		if w.holding() {
			held[w.resource()] = w.LeaseToken
		}
	}
	c.mu.Unlock()
	for res, lt := range held {
		if err := c.call(ctx, func(tok string) error { return c.client().ReleaseLease(ctx, tok, res, lt) }); err != nil {
			c.logf("debug", "releasing %s: %v", res, err)
		}
	}
}

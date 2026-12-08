package core

// File Issues on this device (ADR 0008). The member maps an empty folder,
// attached to this plugin, as a project's file workspace. A local launch
// replaces its contents with the project workspace's current revision —
// read from Cloister, never written back there — and records that base; the
// task runs in the folder as its owner, without a worktree. At each turn end
// the folder is compared with the base, every blob of the result is uploaded
// to sync as the member, and the manifest goes to the Issue's file-delivery
// with the base as parent. The proposal id is the deliverable's revision.
//
// Where Alcove runs the folder's sessions in session layers (ADR 0015 决定
// 7), the folder stays the pulled base (the launch hook says the layers are
// delivered, never merged back): the task works in its own layer, and what
// is delivered is the layer's latest commit, which Alcove exports whole
// (layers.snapshot); the commit is recorded with the delivery.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"time"

	"github.com/yiyiSmallti/precinct-dovetail/plugins/alcove/cloister/internal/cloister"
	alcove "github.com/yiyiSmallti/precinct-dovetail/sdk/alcove-plugin-go"
)

// FileWS is a folder attached to this plugin as the place a project's file
// Issues run on this device. The plugin owns its contents: each launch
// replaces them with the project workspace's current revision.
type FileWS struct {
	AlcoveID string `json:"alcove_id"`
	Project  string `json:"project"`
	Name     string `json:"name"`
	Dir      string `json:"dir"`
}

func (c *Core) fileWorkspaceLocked(project string) *FileWS {
	for _, w := range c.st.FileWorkspaces {
		if w.Project == project {
			return w
		}
	}
	return nil
}

// launchProjectFile takes a file Issue's local launch; the caller holds no lock.
func (c *Core) launchProjectFile(q projectLaunch) launchAnswer {
	project := q.Project.ProjectID
	c.mu.Lock()
	defer c.mu.Unlock()
	ws := c.fileWorkspaceLocked(project)
	if ws == nil {
		if c.st.WantedFiles == nil {
			c.st.WantedFiles = map[string]bool{}
		}
		c.st.WantedFiles[project] = true
		c.save()
		c.spawn(c.refreshUI)
		return launchAnswer{Reason: fmt.Sprintf("项目 %s 还没有对应本机的文件工作区：请在连廊设置的「组织工作区」里把一个空文件夹设为这个项目的文件工作区", project)}
	}
	for _, x := range c.st.ProjectLocal {
		if x.Workspace == ws.AlcoveID && x.State != "pushed" && x.State != "stopped" && x.State != "failed" {
			return launchAnswer{Reason: fmt.Sprintf("文件工作区「%s」里还有没交付完的任务「%s」", ws.Name, x.Title)}
		}
	}
	if c.st.ProjectLocal == nil {
		c.st.ProjectLocal = map[string]*ProjectLocal{}
	}
	t := &ProjectLocal{TaskID: q.TaskID, TicketID: q.TicketID, Title: q.Title, Prompt: q.Prompt, Executor: q.Executor,
		ProjectID: project, IssueID: q.Project.IssueID, Generation: q.Project.Generation,
		Kind: "file", Workspace: ws.AlcoveID, Dir: ws.Dir, State: "starting"}
	c.st.ProjectLocal[q.TaskID] = t
	if err := c.save(); err != nil {
		delete(c.st.ProjectLocal, q.TaskID)
		return launchAnswer{Reason: "the plugin could not store the task"}
	}
	c.spawn(func() { c.startProjectLocal(q.TaskID) })
	return launchAnswer{Accepted: true}
}

// pullProjectFiles makes dir a copy of the project workspace's latest
// revision (none yet: an empty folder) and answers that revision and the
// copy's files.
func (c *Core) pullProjectFiles(ctx context.Context, project, dir string) (int, map[string]FileState, error) {
	if err := safeDir(dir); err != nil {
		return 0, nil, err
	}
	var rev cloister.Revision
	err := c.call(ctx, func(tok string) (err error) {
		rev, err = c.client().ProjectRevision(ctx, tok, project, 0)
		return err
	})
	if cloister.Status(err) == 404 {
		rev, err = cloister.Revision{}, nil
	}
	if err != nil {
		return 0, nil, fmt.Errorf("读取项目工作区的版本：%w", err)
	}
	old, err := os.ReadDir(dir)
	if err != nil {
		return 0, nil, err
	}
	for _, e := range old {
		if err := os.RemoveAll(filepath.Join(dir, e.Name())); err != nil {
			return 0, nil, err
		}
	}
	for _, e := range rev.Entries {
		p := filepath.Join(dir, filepath.FromSlash(e.Path))
		if !filepath.IsLocal(filepath.FromSlash(e.Path)) || safeTarget(dir, p) != nil {
			return 0, nil, fmt.Errorf("项目工作区里的路径 %q 不在文件夹内", e.Path)
		}
		var b []byte
		if err := c.call(ctx, func(tok string) (err error) {
			b, err = c.client().ProjectWorkspaceFile(ctx, tok, project, rev.Revision, e.Path, e.SHA256)
			return err
		}); err != nil {
			return 0, nil, fmt.Errorf("下载 %s：%w", e.Path, err)
		}
		if err := writeFileAtomic(p, b, e.Mode); err != nil {
			return 0, nil, err
		}
	}
	files, _, err := scan(dir, nil)
	if err != nil {
		return 0, nil, err
	}
	// Files over the sync limit are not scanned; the base still has them.
	for _, e := range rev.Entries {
		if _, ok := files[e.Path]; !ok {
			files[e.Path] = FileState{SHA256: e.SHA256, Size: e.Size, Mode: e.Mode}
		}
	}
	return rev.Revision, files, nil
}

// fileChanges compares dir with base: the folder's files (a file over the
// sync limit only when it is the base's, unchanged) and the paths added,
// changed or removed.
func fileChanges(dir string, base map[string]FileState) (map[string]FileState, []string, error) {
	cur, skipped, err := scan(dir, base)
	if err != nil {
		return nil, nil, err
	}
	for _, p := range skipped {
		b, ok := base[p]
		sha, err := hashFile(filepath.Join(dir, filepath.FromSlash(p)))
		if !ok || err != nil || sha != b.SHA256 {
			return nil, nil, fmt.Errorf("%s 超过 %d MiB，不能作为交付提交", p, MaxSyncFile>>20)
		}
		cur[p] = b
	}
	var paths []string
	for p, f := range cur {
		if b, ok := base[p]; !ok || b.SHA256 != f.SHA256 || b.Mode != f.Mode {
			paths = append(paths, p)
		}
	}
	for p := range base {
		if _, ok := cur[p]; !ok {
			paths = append(paths, p)
		}
	}
	sort.Strings(paths)
	return cur, paths, nil
}

// submitProjectFile delivers what the task left in its copy; the caller
// set the state to pushing.
func (c *Core) submitProjectFile(id string) {
	c.mu.Lock()
	t := c.st.ProjectLocal[id]
	project, issue, dir, base, parent := t.ProjectID, t.IssueID, t.Dir, t.BaseFiles, t.Base
	ws, session := t.Workspace, t.Session
	// A stop cancels the delivery; Close leaves it to the next start.
	ctx, cancel := context.WithTimeout(c.life(), 10*time.Minute)
	defer cancel()
	if c.projectPush == nil {
		c.projectPush = map[string]context.CancelFunc{}
	}
	c.projectPush[id] = cancel
	c.mu.Unlock()
	var err error
	commit := ""
	if lh := c.layersHost(); lh != nil && session != "" && c.usesLayers(ws) {
		// The task's session layer: its latest commit, exported whole.
		var snap alcove.LayerSnapshot
		if snap, err = lh.LayersSnapshot(ctx, ws, session); err != nil {
			err = fmt.Errorf("取会话层的最新提交：%w", err)
		}
		dir, commit = snap.Dir, snap.Commit
	}
	var files map[string]FileState
	var paths []string
	if err == nil {
		files, paths, err = fileChanges(dir, base)
	}
	if err == nil && len(paths) == 0 {
		err = errors.New("任务没有改动文件工作区里的任何文件，没有可提交的交付")
	}
	if err == nil && len(files) == 0 {
		err = errors.New("交付不能是空的文件夹")
	}
	if err == nil {
		err = c.uploadBlobs(ctx, dir, files)
	}
	var proposal string
	if err == nil {
		err = c.call(ctx, func(tok string) (err error) {
			proposal, err = c.client().FileDelivery(ctx, tok, project, issue, parent, entries(files))
			return err
		})
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.projectPush, id)
	if t.State != "pushing" || c.life().Err() != nil {
		return
	}
	if err != nil {
		t.State, t.PushErr = "push_failed", err.Error()
		c.save()
		c.spawn(func() { c.upsertDeliverRow(id) })
		return
	}
	t.State, t.PushErr, t.Proposal, t.Paths, t.LayerCommit = "pushed", "", proposal, paths, commit
	c.queueProjectEventLocked(t, fmt.Sprintf("r%d", t.Turns), map[string]any{"kind": "report", "text": t.Report, "final": true, "state": "ready",
		"deliverable": map[string]any{"kind": "file", "paths": paths, "revision": proposal}})
	t.Report = ""
	c.save()
	c.spawn(func() { c.upsertDeliverRow(id) })
}

// fileDeliverRow is the panel row of a file task's delivery.
func fileDeliverRow(t *ProjectLocal, row *alcove.PanelTask) bool {
	switch t.State {
	case "push_failed":
		row.Title, row.State = "提交没有成功："+t.Title, "waiting"
		row.Detail = "改动先以你的成员身份上传到连廊，再作为这个文件类 Issue 的交付提交。\n\n" + t.PushErr
		row.Actions = []alcove.PanelAction{{ID: "retry_submit", Label: "重试提交", Style: "primary"}}
	case "pushed":
		row.Title, row.State = "已提交交付："+t.Title, "done"
		row.Detail = fmt.Sprintf("基于项目工作区版本 %d 的改动已提交，等待评审。", t.Base)
		row.Deliverable = &alcove.PanelDeliverable{Kind: "revision", Summary: fmt.Sprintf("%d 个文件", len(t.Paths))}
	default:
		return false
	}
	return true
}

// markFiles makes an empty folder the place project's file Issues run here.
func (c *Core) markFiles(ctx context.Context, ws alcove.Workspace, project string) error {
	if err := safeDir(ws.Dir); err != nil {
		return err
	}
	if exec.CommandContext(ctx, "git", "-C", ws.Dir, "rev-parse", "--git-dir").Run() == nil {
		return fmt.Errorf("「%s」是 git 仓库：文件工作区要选一个空的普通文件夹", ws.Name)
	}
	if des, err := os.ReadDir(ws.Dir); err != nil || len(des) > 0 {
		return fmt.Errorf("「%s」不是空文件夹：每个任务开工时会换成项目工作区的副本", ws.Name)
	}
	c.mu.Lock()
	taken := c.fileWorkspaceLocked(project) != nil
	c.mu.Unlock()
	if taken {
		return fmt.Errorf("项目 %s 已经有文件工作区了", project)
	}
	if err := c.h.WorkspaceAttach(ctx, ws.ID); err != nil {
		return fmt.Errorf("让 Alcove 把工作区交给组织网关：%w", err)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.st.FileWorkspaces == nil {
		c.st.FileWorkspaces = map[string]*FileWS{}
	}
	c.st.FileWorkspaces[ws.ID] = &FileWS{AlcoveID: ws.ID, Project: project, Name: ws.Name, Dir: ws.Dir}
	delete(c.st.WantedFiles, project)
	return c.save()
}

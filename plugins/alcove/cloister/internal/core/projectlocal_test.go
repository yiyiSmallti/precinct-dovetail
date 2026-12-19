package core

// Device-run project tasks (ADR 0008), from the engine's task.launch over
// the org link to a pushed branch and the report daily hands the engine.
// Ways this can fail, each checked below:
//  1. A launch with a local executor still goes to Cloister's cloud
//     dispatch, or a cloud-sandbox launch stops going there.
//  2. An unmapped repository starts the task anywhere instead of refusing
//     and offering the mapping on the settings page.
//  3. A folder that is not a clone of the repository is accepted as its
//     code workspace.
//  4. task.start does not pin the mapped workspace, the Issue's branch and
//     the executor, so Alcove asks the user or runs elsewhere.
//  5. The turn's changes are not committed, or the push goes to another
//     branch than Cloister names; the report reaches the engine before the
//     push, or without the code deliverable. This device holds no Gitea
//     credential here, so the pull request cannot be opened as the member
//     (TestProjectLocalOpensPullRequest opens it): the report says why and
//     carries the compare URL, and the row keeps 开 PR on it.
//  6. A failed push is lost instead of shown with 重试推送, or the retry
//     does not push.
//  7. task.input and task.stop of a device-run task go to Cloister instead
//     of the session.
//  8. A file Issue is run without the project's file workspace, outside
//     the copy of its latest revision, or in a git worktree; its changes
//     are proposed without the member's blobs, the base as parent, or the
//     revision in the report; a failed proposal is lost instead of shown
//     with 重试提交 (TestProjectFileTaskRunsOnDevice).
//  9. Where Alcove runs the file workspace in session layers (ADR 0015 决定
//     7): the launch hook does not say the layers are delivered (Alcove
//     would merge them into the pulled base), or the delivery is taken from
//     the folder instead of the session layer's latest commit, or loses the
//     base as parent (TestProjectFileTaskRunsOnDevice, its second task).

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	alcove "github.com/yiyiSmallti/precinct-dovetail/sdk/alcove-plugin-go"
)

func gitT(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@t", "-c", "init.defaultBranch=main"}, args...)...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func TestProjectTaskRunsOnDevice(t *testing.T) {
	c, fc, h, d := setup(t, Config{Panel: true})
	ctx := context.Background()
	fc.with(func() { fc.approved = true })
	join(t, c, fc, h)
	eventually(t, "stream connected", func() bool { return strings.Contains(c.Status(), "已连接") })
	botRunsOn(t, fc, "device")
	eventually(t, "bot active here", func() bool { c.syncInstances(ctx); return c.botActive() })

	root := t.TempDir()
	bare := filepath.Join(root, "app.git")
	clone := filepath.Join(root, "app")
	os.MkdirAll(bare, 0o755)
	gitT(t, bare, "init", "--bare")
	gitT(t, root, "clone", bare, clone)
	os.WriteFile(filepath.Join(clone, "README.md"), []byte("app\n"), 0o644)
	gitT(t, clone, "add", "-A")
	gitT(t, clone, "commit", "-m", "init")
	gitT(t, clone, "push", "origin", "HEAD:main")
	other := filepath.Join(root, "other")
	os.MkdirAll(other, 0o755)
	gitT(t, other, "init")

	const project, issue, fileIssue = "p1", "0b9c6a7e-0000-4000-8000-000000000001", "0b9c6a7e-0000-4000-8000-000000000002"
	branch := "issue-" + issue
	cloneURL := bare
	fc.with(func() {
		fc.projects = func(w http.ResponseWriter, r *http.Request, p string) bool {
			switch p {
			case "/v1/projects/" + project + "/board":
				writeJSON(w, 200, map[string]any{"issues": []map[string]any{
					{"id": issue, "kind": "code", "repo": "acme/app"}, {"id": fileIssue, "kind": "file"}}})
				return true
			case "/v1/projects/" + project + "/issues/" + issue + "/branch":
				writeJSON(w, 200, map[string]any{"branch": branch, "base": "main",
					"repo": map[string]any{"owner": "acme", "name": "app", "clone_url": cloneURL, "web_url": "https://gitea.test/acme/app"}})
				return true
			}
			return false
		}
	})
	// Alcove's part: the task runs in a worktree of the mapped clone.
	h.mu.Lock()
	h.startAnswer = func(req alcove.TaskRequest) alcove.TaskStart {
		wt := filepath.Join(root, "worktrees", req.Worktree)
		gitT(t, clone, "worktree", "add", "-b", "alcove/"+req.Branch, wt)
		return alcove.TaskStart{Accepted: true, WorkspaceID: req.WorkspaceID, SessionID: "task-" + req.ID, WorktreePath: wt, Branch: "alcove/" + req.Branch}
	}
	h.mu.Unlock()
	link := (*linkHandler)(c)
	launch := func(task, executor, iss, deliverable string) map[string]any {
		t.Helper()
		raw, _ := json.Marshal(map[string]any{"taskId": task, "assignmentId": task, "ticketId": "tk_" + task, "title": "修首页",
			"prompt": "把首页标题改成 Hello", "origin": "project", "triggerId": "trg_" + task, "executor": executor,
			"worktree": map[string]any{"name": "fix-home"},
			"project":  map[string]any{"projectId": project, "issueId": iss, "generation": 1, "deliverable": deliverable}})
		res, err := link.ProjectTask(ctx, "launch", raw)
		if err != nil {
			t.Fatalf("launch %s: %v", task, err)
		}
		var out map[string]any
		json.Unmarshal(res, &out)
		return out
	}
	localEvent := func(id string) map[string]any {
		d.mu.Lock()
		defer d.mu.Unlock()
		for _, u := range d.localEvents {
			if ev, _ := u["event"].(map[string]any); ev["id"] == id {
				return ev
			}
		}
		return nil
	}

	// 2: unmapped repository → refused, mapping offered.
	if out := launch("as_1", "codex", issue, "code"); out["accepted"] != false || !strings.Contains(fmt.Sprint(out["reason"]), "acme/app") {
		t.Fatalf("unmapped launch: %v", out)
	}
	c.mu.Lock()
	c.known["ws_repo"] = alcove.Workspace{ID: "ws_repo", Name: "app", Dir: clone, Owner: "personal"}
	c.known["ws_other"] = alcove.Workspace{ID: "ws_other", Name: "other", Dir: other, Owner: "personal"}
	c.mu.Unlock()
	// No folder has acme/app as a remote yet: the page says what to do.
	c.refreshUI()
	if page := fmt.Sprint(c.Page()); !strings.Contains(page, "仓库 acme/app 有代码类 Issue 等着在本机做") || strings.Contains(page, "code_ws:") {
		t.Fatalf("settings page before a clone: %s", page)
	}
	// 3: not a clone of the repository.
	if err := c.markWorkspace(ctx, "ws_other", "repo:acme/app"); err == nil || !strings.Contains(err.Error(), "remote") {
		t.Fatalf("a folder without the repo's remote was taken: %v", err)
	}
	// Its remote fixed, the clone (and only it) gets one button that does it.
	gitT(t, clone, "remote", "set-url", "origin", "https://gitea.test/acme/app.git")
	c.refreshUI()
	page := fmt.Sprint(c.Page())
	if !strings.Contains(page, "code_ws:ws_repo:acme/app") || strings.Contains(page, "code_ws:ws_other") || strings.Contains(page, "等着在本机做") {
		t.Fatalf("settings page does not offer the clone: %s", page)
	}
	if err := c.UIAction(ctx, SettingsID, "code_ws:ws_repo:acme/app", []byte(`{"values":{}}`)); err != nil {
		t.Fatal(err)
	}
	h.mu.Lock()
	attached := strings.Join(h.attaches, ",")
	h.mu.Unlock()
	if !strings.Contains(attached, "ws_repo") {
		t.Fatalf("code workspace not attached: %s", attached)
	}

	// 8: a file Issue needs the project's file workspace (TestProjectFileTaskRunsOnDevice).
	if out := launch("as_f", "codex", fileIssue, "file"); out["accepted"] != false || !strings.Contains(fmt.Sprint(out["reason"]), "文件工作区") {
		t.Fatalf("file issue launch: %v", out)
	}
	// A start Alcove refuses (its fetch had no credential): the attempt
	// fails here, and the engine hears the Ticket is blocked with git's own
	// words, the token taken out of the remote — not failed, which would
	// hand the Issue back unassigned.
	h.mu.Lock()
	answer := h.startAnswer
	h.startAnswer = func(alcove.TaskRequest) alcove.TaskStart {
		return alcove.TaskStart{Reason: "git fetch 失败：fatal: Authentication failed for 'https://lss:tok-0123456789@gitea.test/acme/app.git/'"}
	}
	h.mu.Unlock()
	if out := launch("as_r", "codex", issue, "code"); out["accepted"] != true {
		t.Fatalf("launch before the refused start: %v", out)
	}
	eventually(t, "the refused start reaches daily", func() bool { return localEvent("as_r:failed") != nil })
	if ev := fmt.Sprint(localEvent("as_r:failed")); !strings.Contains(ev, "kind:report") || !strings.Contains(ev, "state:blocked") ||
		!strings.Contains(ev, "Authentication failed for 'https://***@gitea.test/acme/app.git/'") || strings.Contains(ev, "tok-0123456789") {
		t.Fatalf("refused start event: %s", ev)
	}
	h.mu.Lock()
	h.startAnswer, h.starts = answer, nil
	h.mu.Unlock()

	// 4: pinned start.
	if out := launch("as_2", "codex", issue, "code"); out["accepted"] != true {
		t.Fatalf("mapped launch: %v", out)
	}
	eventually(t, "task.start", func() bool { h.mu.Lock(); defer h.mu.Unlock(); return len(h.starts) == 1 })
	h.mu.Lock()
	req := h.starts[0]
	h.mu.Unlock()
	if req.WorkspaceID != "ws_repo" || req.Branch != branch || req.Worktree != branch || req.Executor != "codex" {
		t.Fatalf("task.start: %+v", req)
	}
	eventually(t, "started reaches daily", func() bool { return localEvent("as_2:started") != nil })

	// 7: input and stop of the device-run task go to its session.
	raw, _ := json.Marshal(map[string]any{"taskId": "as_2", "inputId": "in_1", "text": "顺便改副标题"})
	if res, err := link.ProjectTask(ctx, "input", raw); err != nil || !strings.Contains(string(res), `"delivered":true`) {
		t.Fatalf("input: %s %v", res, err)
	}
	h.mu.Lock()
	prompts := strings.Join(h.prompts, "\n")
	h.mu.Unlock()
	if !strings.Contains(prompts, "ws_repo|task-as_2|顺便改副标题") {
		t.Fatalf("input not prompted: %s", prompts)
	}

	// 5: the turn's changes are committed and pushed to Cloister's branch,
	// then the report goes with the code deliverable.
	wt := filepath.Join(root, "worktrees", branch)
	os.WriteFile(filepath.Join(wt, "index.html"), []byte("<h1>Hello</h1>\n"), 0o644)
	fc.with(func() { cloneURL = filepath.Join(root, "missing.git") }) // 6: the first push fails
	c.SessionIdle(alcove.SessionIdle{WorkspaceID: "ws_repo", SessionID: "task-as_2", Text: "标题已改"})
	eventually(t, "push failure on the panel", func() bool {
		h.mu.Lock()
		defer h.mu.Unlock()
		row, ok := h.tasks[deliverPrefix+"as_2"]
		return ok && len(row.Actions) == 1 && row.Actions[0].ID == "retry_push"
	})
	if localEvent("as_2:r1") != nil {
		t.Fatal("the report went to the engine before the push")
	}
	fc.with(func() { cloneURL = bare })
	if ok, why := c.PanelTaskEdit(deliverPrefix+"as_2", map[string]any{"action": "retry_push"}); !ok {
		t.Fatalf("retry: %s", why)
	}
	eventually(t, "report with the code deliverable", func() bool { return localEvent("as_2:r1") != nil })
	ev := localEvent("as_2:r1")
	del, _ := ev["deliverable"].(map[string]any)
	if text, _ := ev["text"].(string); !strings.HasPrefix(text, "标题已改") || !strings.Contains(text, "没能用成员的 Gitea 账号开 PR：这台设备还没有你的 Gitea 凭据") ||
		ev["state"] != "ready" || del["kind"] != "code" || del["repo"] != "acme/app" || del["branch"] != branch ||
		del["url"] != "https://gitea.test/acme/app/compare/main..."+branch {
		t.Fatalf("report: %v", ev)
	}
	if got := gitT(t, bare, "show", branch+":index.html"); got != "<h1>Hello</h1>" {
		t.Fatalf("pushed branch content: %q", got)
	}
	h.mu.Lock()
	row := h.tasks[deliverPrefix+"as_2"]
	h.mu.Unlock()
	if len(row.Actions) != 1 || row.Actions[0].ID != "open_pr" || row.Deliverable == nil || row.Deliverable.URL != del["url"] ||
		row.State != "waiting" || !strings.Contains(row.Detail, "这台设备还没有你的 Gitea 凭据") {
		t.Fatalf("pushed row: %+v", row)
	}
	if ok, why := c.PanelTaskEdit(deliverPrefix+"as_2", map[string]any{"action": "open_pr"}); !ok {
		t.Fatalf("open PR: %s", why)
	}
	h.mu.Lock()
	opened := h.opened[len(h.opened)-1]
	h.mu.Unlock()
	if opened != del["url"] {
		t.Fatalf("opened %s", opened)
	}

	// 7: stop cancels the session.
	raw, _ = json.Marshal(map[string]any{"taskId": "as_2", "reason": "done"})
	if _, err := link.ProjectTask(ctx, "stop", raw); err != nil {
		t.Fatal(err)
	}
	h.mu.Lock()
	cancels := strings.Join(h.cancels, ",")
	h.mu.Unlock()
	if !strings.Contains(cancels, "ws_repo|task-as_2") {
		t.Fatalf("stop not cancelled: %s", cancels)
	}
	// 1: a cloud-sandbox launch is not taken here.
	raw, _ = json.Marshal(map[string]any{"taskId": "as_c", "executor": cloudSandbox, "project": map[string]any{"projectId": project, "issueId": issue, "generation": 1}})
	if handled, _, _ := c.projectLocal(ctx, "launch", raw); handled {
		t.Fatal("a cloud-sandbox launch stayed on the device")
	}
}

// A file Issue runs in a copy of the project workspace and is delivered as a
// proposed revision: the copy is the project's latest revision, the task
// starts there without a worktree, and the turn's changes are uploaded as
// the member and proposed with the base as parent.
func TestProjectFileTaskRunsOnDevice(t *testing.T) {
	c, fc, h, d := setup(t, Config{Panel: true})
	ctx := context.Background()
	fc.with(func() { fc.approved = true })
	join(t, c, fc, h)
	eventually(t, "stream connected", func() bool { return strings.Contains(c.Status(), "已连接") })
	botRunsOn(t, fc, "device")
	eventually(t, "bot active here", func() bool { c.syncInstances(ctx); return c.botActive() })

	const project, issue = "p1", "0b9c6a7e-0000-4000-8000-000000000002"
	sum := func(b string) string { s := sha256.Sum256([]byte(b)); return hex.EncodeToString(s[:]) }
	base := map[string]string{"notes/a.md": "旧的 a\n", "keep.txt": "不动\n", "drop.txt": "要删\n"}
	var baseEntries []map[string]any
	for p, b := range base {
		baseEntries = append(baseEntries, map[string]any{"path": p, "sha256": sum(b), "size": len(b)})
	}
	blobs := map[string][]byte{} // the member's sync namespace
	var deliveries []map[string]any
	failDelivery := true
	fc.with(func() {
		fc.projects = func(w http.ResponseWriter, r *http.Request, p string) bool {
			rev := "/v1/sync/projects/" + project + "/workspaces/" + project + "/revisions/"
			switch {
			case p == "/v1/projects/"+project+"/board":
				writeJSON(w, 200, map[string]any{"issues": []map[string]any{{"id": issue, "kind": "file"}}})
			case p == rev+"latest":
				writeJSON(w, 200, map[string]any{"workspace_id": project, "revision": 3, "parent": 2, "entries": baseEntries})
			case p == rev+"3/file":
				b, ok := base[r.URL.Query().Get("path")]
				if !ok {
					writeJSON(w, 404, map[string]any{"error": "not_found"})
					return true
				}
				w.Write([]byte(b))
			case p == "/v1/sync/blobs/missing":
				var q struct {
					SHA256 []string `json:"sha256"`
				}
				json.NewDecoder(r.Body).Decode(&q)
				missing := []string{}
				for _, s := range q.SHA256 {
					if blobs[s] == nil {
						missing = append(missing, s)
					}
				}
				writeJSON(w, 200, map[string]any{"missing": missing})
			case strings.HasPrefix(p, "/v1/sync/blobs/") && r.Method == "PUT":
				b, _ := io.ReadAll(r.Body)
				blobs[strings.TrimPrefix(p, "/v1/sync/blobs/")] = b
				w.WriteHeader(204)
			case p == "/v1/projects/"+project+"/issues/"+issue+"/file-delivery" && r.Method == "POST":
				var q map[string]any
				json.NewDecoder(r.Body).Decode(&q)
				deliveries = append(deliveries, q)
				if failDelivery {
					writeJSON(w, 409, map[string]any{"error": "issue_not_active", "message": "Issue 不在进行中"})
					return true
				}
				writeJSON(w, 201, map[string]any{"revision": "prop_1"})
			default:
				return false
			}
			return true
		}
	})
	root := t.TempDir()
	folder := filepath.Join(root, "files")
	os.MkdirAll(folder, 0o755)
	h.mu.Lock()
	h.startAnswer = func(req alcove.TaskRequest) alcove.TaskStart {
		return alcove.TaskStart{Accepted: true, WorkspaceID: req.WorkspaceID, SessionID: "task-" + req.ID}
	}
	h.mu.Unlock()
	link := (*linkHandler)(c)
	launch := func(task string) map[string]any {
		t.Helper()
		raw, _ := json.Marshal(map[string]any{"taskId": task, "assignmentId": task, "ticketId": "tk_" + task, "title": "整理笔记",
			"prompt": "改写 notes/a.md", "origin": "project", "executor": "codex",
			"project": map[string]any{"projectId": project, "issueId": issue, "generation": 1, "deliverable": "file"}})
		res, err := link.ProjectTask(ctx, "launch", raw)
		if err != nil {
			t.Fatalf("launch %s: %v", task, err)
		}
		var out map[string]any
		json.Unmarshal(res, &out)
		return out
	}
	localEvent := func(id string) map[string]any {
		d.mu.Lock()
		defer d.mu.Unlock()
		for _, u := range d.localEvents {
			if ev, _ := u["event"].(map[string]any); ev["id"] == id {
				return ev
			}
		}
		return nil
	}

	// Unmapped project → refused, the mapping is offered.
	if out := launch("fs_1"); out["accepted"] != false || !strings.Contains(fmt.Sprint(out["reason"]), "文件工作区") {
		t.Fatalf("unmapped launch: %v", out)
	}
	c.mu.Lock()
	c.known["ws_files"] = alcove.Workspace{ID: "ws_files", Name: "files", Dir: folder, Owner: "personal"}
	c.mu.Unlock()
	if page := fmt.Sprint(c.Page()); !strings.Contains(page, "files:"+project) {
		t.Fatalf("settings page does not offer the mapping: %s", page)
	}
	os.WriteFile(filepath.Join(folder, "mine.txt"), []byte("x"), 0o644)
	if err := c.markWorkspace(ctx, "ws_files", "files:"+project); err == nil || !strings.Contains(err.Error(), "空文件夹") {
		t.Fatalf("a folder with files was taken: %v", err)
	}
	os.Remove(filepath.Join(folder, "mine.txt"))
	vals, _ := json.Marshal(map[string]any{"values": map[string]any{"mark:ws_files": "files:" + project}})
	if err := c.UIAction(ctx, SettingsID, "mark_apply:ws_files", vals); err != nil {
		t.Fatal(err)
	}
	h.mu.Lock()
	attached := strings.Join(h.attaches, ",")
	h.mu.Unlock()
	if !strings.Contains(attached, "ws_files") {
		t.Fatalf("file workspace not attached: %s", attached)
	}

	// The copy is the base revision; the task starts there as owner, no worktree.
	if out := launch("fs_2"); out["accepted"] != true {
		t.Fatalf("mapped launch: %v", out)
	}
	eventually(t, "task.start", func() bool { h.mu.Lock(); defer h.mu.Unlock(); return len(h.starts) == 1 })
	h.mu.Lock()
	req := h.starts[0]
	h.mu.Unlock()
	if req.WorkspaceID != "ws_files" || req.Worktree != "" || req.Branch != "" || req.Executor != "codex" {
		t.Fatalf("task.start: %+v", req)
	}
	for p, b := range base {
		if got, _ := os.ReadFile(filepath.Join(folder, filepath.FromSlash(p))); string(got) != b {
			t.Fatalf("copy of %s: %q", p, got)
		}
	}
	c.mu.Lock()
	pl := c.st.ProjectLocal["fs_2"]
	gotBase, kind := pl.Base, pl.Kind
	c.mu.Unlock()
	if gotBase != 3 || kind != "file" {
		t.Fatalf("base %d kind %s", gotBase, kind)
	}
	eventually(t, "started reaches daily", func() bool { return localEvent("fs_2:started") != nil })
	if out := launch("fs_3"); out["accepted"] != false || !strings.Contains(fmt.Sprint(out["reason"]), "没交付完") {
		t.Fatalf("second launch into a busy copy: %v", out)
	}

	// Turn end: changes uploaded as the member, proposed on parent 3; the
	// first proposal fails → 重试提交 on the panel.
	os.WriteFile(filepath.Join(folder, "notes", "a.md"), []byte("新的 a\n"), 0o644)
	os.WriteFile(filepath.Join(folder, "new.md"), []byte("新增\n"), 0o644)
	os.Remove(filepath.Join(folder, "drop.txt"))
	c.SessionIdle(alcove.SessionIdle{WorkspaceID: "ws_files", SessionID: "task-fs_2", Text: "笔记已整理"})
	eventually(t, "delivery failure on the panel", func() bool {
		h.mu.Lock()
		defer h.mu.Unlock()
		row, ok := h.tasks[deliverPrefix+"fs_2"]
		return ok && len(row.Actions) == 1 && row.Actions[0].ID == "retry_submit" && row.Actions[0].Label == "重试提交"
	})
	if localEvent("fs_2:r1") != nil {
		t.Fatal("the report went to the engine before the delivery")
	}
	if ok, _ := c.PanelTaskEdit(deliverPrefix+"fs_2", map[string]any{"action": "retry_push"}); ok {
		t.Fatal("a file task took retry_push")
	}
	fc.with(func() { failDelivery = false })
	if ok, why := c.PanelTaskEdit(deliverPrefix+"fs_2", map[string]any{"action": "retry_submit"}); !ok {
		t.Fatalf("retry: %s", why)
	}
	eventually(t, "report with the file deliverable", func() bool { return localEvent("fs_2:r1") != nil })
	ev := localEvent("fs_2:r1")
	del, _ := ev["deliverable"].(map[string]any)
	if ev["text"] != "笔记已整理" || ev["state"] != "ready" || del["kind"] != "file" || del["revision"] != "prop_1" ||
		fmt.Sprint(del["paths"]) != "[drop.txt new.md notes/a.md]" {
		t.Fatalf("report: %v", ev)
	}
	fc.with(func() {
		last := deliveries[len(deliveries)-1]
		if len(deliveries) != 2 || last["parent"] != float64(3) {
			t.Fatalf("deliveries: %v", deliveries)
		}
		got := map[string]string{}
		for _, e := range last["entries"].([]any) {
			m := e.(map[string]any)
			got[m["path"].(string)] = m["sha256"].(string)
		}
		want := map[string]string{"notes/a.md": sum("新的 a\n"), "keep.txt": sum("不动\n"), "new.md": sum("新增\n")}
		if fmt.Sprint(got) != fmt.Sprint(want) {
			t.Fatalf("entries: %v", got)
		}
		for _, s := range want {
			if blobs[s] == nil {
				t.Fatalf("blob %s not uploaded as the member", s)
			}
		}
	})
	h.mu.Lock()
	row := h.tasks[deliverPrefix+"fs_2"]
	h.mu.Unlock()
	if len(row.Actions) != 0 || row.Deliverable == nil || row.Deliverable.Kind != "revision" {
		t.Fatalf("delivered row: %+v", row)
	}

	// Session layers (ADR 0015 决定 7): the hook says the folder's layers
	// are delivered; the next task's delivery is the layer's latest commit,
	// exported by Alcove, not the folder (which stays the pulled base).
	env, _ := c.LaunchHook(ctx, "ws_files")
	if env[EnvLayerDeliver] != "1" {
		t.Fatalf("launch hook of the file workspace: %v", env)
	}
	snap := filepath.Join(root, "snapshot")
	os.MkdirAll(filepath.Join(snap, "notes"), 0o755)
	os.WriteFile(filepath.Join(snap, "notes", "a.md"), []byte("层里改的 a\n"), 0o644)
	os.WriteFile(filepath.Join(snap, "keep.txt"), []byte("不动\n"), 0o644)
	os.WriteFile(filepath.Join(snap, "层.md"), []byte("层里新建\n"), 0o644)
	h.mu.Lock()
	h.layers = &fakeLayers{on: map[string]bool{"ws_files": true}, snapshots: map[string]alcove.LayerSnapshot{
		"ws_files|task-fs_4": {Commit: "12ab34cd", Branch: "s-fs4", Dir: snap}}}
	h.mu.Unlock()
	if out := launch("fs_4"); out["accepted"] != true {
		t.Fatalf("launch after the delivery: %v", out)
	}
	eventually(t, "fs_4 started", func() bool { return localEvent("fs_4:started") != nil })
	// The executor wrote its layer only: the folder is the base.
	for p, b := range base {
		if got, _ := os.ReadFile(filepath.Join(folder, filepath.FromSlash(p))); string(got) != b {
			t.Fatalf("folder %s: %q, want the base", p, got)
		}
	}
	c.SessionIdle(alcove.SessionIdle{WorkspaceID: "ws_files", SessionID: "task-fs_4", Text: "层里整理好了"})
	eventually(t, "fs_4 report", func() bool { return localEvent("fs_4:r1") != nil })
	ev = localEvent("fs_4:r1")
	del, _ = ev["deliverable"].(map[string]any)
	if fmt.Sprint(del["paths"]) != "[drop.txt notes/a.md 层.md]" {
		t.Fatalf("layered report: %v", ev)
	}
	fc.with(func() {
		last := deliveries[len(deliveries)-1]
		got := map[string]string{}
		for _, e := range last["entries"].([]any) {
			m := e.(map[string]any)
			got[m["path"].(string)] = m["sha256"].(string)
		}
		want := map[string]string{"notes/a.md": sum("层里改的 a\n"), "keep.txt": sum("不动\n"), "层.md": sum("层里新建\n")}
		if last["parent"] != float64(3) || fmt.Sprint(got) != fmt.Sprint(want) {
			t.Fatalf("layered delivery: parent %v entries %v", last["parent"], got)
		}
	})
	c.mu.Lock()
	commit := c.st.ProjectLocal["fs_4"].LayerCommit
	c.mu.Unlock()
	h.mu.Lock()
	taken := fmt.Sprint(h.layers.taken)
	h.mu.Unlock()
	if commit != "12ab34cd" || taken != "[ws_files|task-fs_4]" {
		t.Fatalf("layer commit %q, snapshots taken %s", commit, taken)
	}

	// The Issue comes back (an approved conflict): the redo pulls the new
	// base and asks Alcove to go on from fs_4's layer (layerFrom); fs_2,
	// delivered from the folder, is not one to go on from.
	// The engine ends the delivered task first: its delivery still counts.
	if _, err := c.projectLocalStop(ctx, "fs_4"); err != nil {
		t.Fatal(err)
	}
	if out := launch("fs_5"); out["accepted"] != true {
		t.Fatalf("launch of the redo: %v", out)
	}
	eventually(t, "fs_5 started", func() bool { return localEvent("fs_5:started") != nil })
	h.mu.Lock()
	var from []string
	for _, s := range h.starts {
		from = append(from, s.ID+"<"+s.LayerFrom)
	}
	h.mu.Unlock()
	if got := from[len(from)-1]; got != "fs_5<fs_4" {
		t.Fatalf("task.starts %v, want the redo to go on from fs_4", from)
	}
	for _, f := range from[:len(from)-1] {
		if !strings.HasSuffix(f, "<") {
			t.Fatalf("task.starts %v: only the redo goes on from a layer", from)
		}
	}
}

// The races of a device-run project task around Alcove's answers: a session
// started after the task was stopped, a turn that ends before the start is
// answered or before a follow-up's prompt returns, and a push under way when
// the task stops.
func TestProjectTaskRaces(t *testing.T) {
	c, fc, h, _ := setup(t, Config{Panel: true})
	ctx := context.Background()
	fc.with(func() { fc.approved = true })
	join(t, c, fc, h)
	task := func(id, state, session string) *ProjectLocal {
		c.mu.Lock()
		defer c.mu.Unlock()
		p := &ProjectLocal{TaskID: id, TicketID: "tk_" + id, Title: "修首页", ProjectID: "p1", IssueID: "i1", Generation: 1,
			Workspace: "ws_repo", State: state, Session: session, Worktree: t.TempDir()}
		if c.st.ProjectLocal == nil {
			c.st.ProjectLocal = map[string]*ProjectLocal{}
		}
		c.st.ProjectLocal[id] = p
		return p
	}
	state := func(p *ProjectLocal) (string, int) { c.mu.Lock(); defer c.mu.Unlock(); return p.State, p.Turns }

	// A stop while Alcove starts the task: the session it started anyway is cancelled.
	late := task("as_late", "starting", "")
	h.mu.Lock()
	h.startAnswer = func(req alcove.TaskRequest) alcove.TaskStart {
		// What projectLocalStop records; it also clears the panel row, which needs this host's lock.
		c.mu.Lock()
		late.State = "stopped"
		c.mu.Unlock()
		return alcove.TaskStart{Accepted: true, WorkspaceID: req.WorkspaceID, SessionID: "task-" + req.ID}
	}
	h.mu.Unlock()
	c.startProjectLocal(late.TaskID)
	eventually(t, "late session cancelled", func() bool {
		h.mu.Lock()
		defer h.mu.Unlock()
		return strings.Contains(strings.Join(h.cancels, ","), "ws_repo|task-as_late")
	})

	// A turn that ends before the start is answered is taken once it is.
	early := task("as_early", "starting", "")
	h.mu.Lock()
	h.startAnswer = func(req alcove.TaskRequest) alcove.TaskStart {
		c.SessionIdle(alcove.SessionIdle{WorkspaceID: req.WorkspaceID, SessionID: "task-" + req.ID, Text: "做完了"})
		return alcove.TaskStart{Accepted: true, WorkspaceID: req.WorkspaceID, SessionID: "task-" + req.ID}
	}
	h.mu.Unlock()
	c.startProjectLocal(early.TaskID)
	if st, turns := state(early); st == "running" || turns != 1 {
		t.Fatalf("early turn end lost: %s, %d turns", st, turns)
	}

	// A follow-up whose turn ends before session.prompt returns.
	follow := task("as_follow", "pushed", "task-as_follow")
	h.mu.Lock()
	h.onPrompt = func(ws, session string) {
		c.SessionIdle(alcove.SessionIdle{WorkspaceID: ws, SessionID: session, Text: "副标题也改了"})
	}
	h.mu.Unlock()
	if res, err := c.projectLocalInput(ctx, follow.TaskID, "in_f", "顺便改副标题"); err != nil || fmt.Sprint(res) != "map[delivered:true]" {
		t.Fatalf("input: %v %v", res, err)
	}
	h.mu.Lock()
	h.onPrompt = nil
	h.mu.Unlock()
	if st, turns := state(follow); st == "running" || turns != 1 {
		t.Fatalf("follow-up turn end lost: %s, %d turns", st, turns)
	}

	// A stop cancels the push under way.
	entered, cancelled := make(chan struct{}), make(chan bool, 1)
	fc.with(func() {
		fc.projects = func(w http.ResponseWriter, r *http.Request, p string) bool {
			if !strings.HasSuffix(p, "/issues/i2/branch") {
				return false
			}
			close(entered)
			select {
			case <-r.Context().Done():
				cancelled <- true
			case <-time.After(10 * time.Second):
				cancelled <- false
			}
			writeJSON(w, 500, map[string]any{"error": "late"})
			return true
		}
	})
	push := task("as_push", "pushing", "task-as_push")
	c.mu.Lock()
	push.IssueID = "i2"
	c.mu.Unlock()
	go c.pushProjectLocal(push.TaskID)
	<-entered
	if _, err := c.projectLocalStop(ctx, push.TaskID); err != nil {
		t.Fatal(err)
	}
	if !<-cancelled {
		t.Fatal("the push went on after the stop")
	}
	if st, _ := state(push); st != "stopped" {
		t.Fatalf("stopped task is %s", st)
	}
	// The pushes of the turns above end before the test's folders go.
	eventually(t, "pushes settled", func() bool {
		h.mu.Lock()
		_, a := h.tasks[deliverPrefix+"as_early"]
		_, b := h.tasks[deliverPrefix+"as_follow"]
		h.mu.Unlock()
		early, _ := state(early)
		follow, _ := state(follow)
		return a && b && early == "push_failed" && follow == "push_failed"
	})
}

func TestIndexDraftUsesOnlyProjectProposalEndpoint(t *testing.T) {
	c, fc, h, _ := setup(t, Config{Panel: true})
	ctx := context.Background()
	fc.with(func() { fc.approved = true })
	join(t, c, fc, h)
	const payload = `{"trigger_id":"chat-17","project":"demo","title":"Mock feature","body":"Plan only","assignee":"receiver"}`
	link := (*linkHandler)(c)
	if _, err := link.ProjectTask(ctx, "issue-draft", json.RawMessage(payload)); err == nil {
		t.Fatal("standby device unexpectedly accepted proposal")
	}

	seen := make(chan string, 1)
	fc.with(func() {
		fc.projects = func(w http.ResponseWriter, r *http.Request, path string) bool {
			if path != "/v1/projects/index-drafts" {
				return false
			}
			encoded, _ := io.ReadAll(r.Body)
			seen <- r.Method + " " + string(encoded)
			if r.Header.Get("Authorization") == "" {
				writeJSON(w, 401, map[string]any{"error": "missing membership credential"})
				return true
			}
			writeJSON(w, 201, map[string]any{"id": "draft-1", "state": "proposed"})
			return true
		}
	})
	botRunsOn(t, fc, "device")
	eventually(t, "bot active here", func() bool { c.syncInstances(ctx); return c.botActive() })
	got, err := link.ProjectTask(ctx, "issue-draft", json.RawMessage(payload))
	if err != nil || !strings.Contains(string(got), `"state":"proposed"`) {
		t.Fatalf("expected a proposal: %s, %v", got, err)
	}
	select {
	case request := <-seen:
		if request != "POST "+payload {
			t.Fatalf("unexpected request %s", request)
		}
	default:
		t.Fatal("did not use project proposal endpoint")
	}
}

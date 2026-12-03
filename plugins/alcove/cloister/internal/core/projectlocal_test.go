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
//     push, or without the code deliverable and compare URL.
//  6. A failed push is lost instead of shown with 重试推送, or the retry
//     does not push.
//  7. task.input and task.stop of a device-run task go to Cloister instead
//     of the session.
//  8. A file Issue is run locally although its delivery path is not there.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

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
	if page := fmt.Sprint(c.Page()); !strings.Contains(page, "repo:acme/app") {
		t.Fatalf("settings page does not offer the mapping: %s", page)
	}
	// 3: not a clone of the repository.
	if err := c.markWorkspace(ctx, "ws_other", "repo:acme/app"); err == nil || !strings.Contains(err.Error(), "remote") {
		t.Fatalf("a folder without the repo's remote was taken: %v", err)
	}
	gitT(t, clone, "remote", "set-url", "origin", "https://gitea.test/acme/app.git")
	vals, _ := json.Marshal(map[string]any{"values": map[string]any{"mark:ws_repo": "repo:acme/app"}})
	if err := c.UIAction(ctx, SettingsID, "submit", vals); err != nil {
		t.Fatal(err)
	}
	h.mu.Lock()
	attached := strings.Join(h.attaches, ",")
	h.mu.Unlock()
	if !strings.Contains(attached, "ws_repo") {
		t.Fatalf("code workspace not attached: %s", attached)
	}

	// 8: file Issues stay in the cloud.
	if out := launch("as_f", "codex", fileIssue, "file"); out["accepted"] != false || !strings.Contains(fmt.Sprint(out["reason"]), "云沙盒") {
		t.Fatalf("file issue launch: %v", out)
	}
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
	if ev["text"] != "标题已改" || ev["state"] != "ready" || del["kind"] != "code" || del["repo"] != "acme/app" || del["branch"] != branch ||
		del["url"] != "https://gitea.test/acme/app/compare/main..."+branch {
		t.Fatalf("report: %v", ev)
	}
	if got := gitT(t, bare, "show", branch+":index.html"); got != "<h1>Hello</h1>" {
		t.Fatalf("pushed branch content: %q", got)
	}
	h.mu.Lock()
	row := h.tasks[deliverPrefix+"as_2"]
	h.mu.Unlock()
	if len(row.Actions) != 1 || row.Actions[0].ID != "open_pr" || row.Deliverable == nil || row.Deliverable.URL != del["url"] {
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

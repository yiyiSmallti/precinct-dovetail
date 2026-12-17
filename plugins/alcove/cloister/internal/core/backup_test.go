package core

import (
	"context"
	"encoding/json"
	"github.com/yiyiSmallti/precinct-dovetail/plugins/alcove/cloister/internal/cloister"
	alcove "github.com/yiyiSmallti/precinct-dovetail/sdk/alcove-plugin-go"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestLocalBackupOneWay(t *testing.T) {
	var commits, blobs atomic.Int32
	var conflict atomic.Bool
	c, h := newInvCore(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		switch {
		case r.Method == "PUT" && strings.HasPrefix(path, "/v1/sync/workspaces/"):
			w.Write([]byte("{}"))
		case strings.HasSuffix(path, "/acquire"):
			w.Write([]byte(`{"lease_token":"lease"}`))
		case strings.HasSuffix(path, "/release"):
			w.Write([]byte("{}"))
		case path == "/v1/sync/blobs/missing":
			var req struct {
				SHA []string `json:"sha256"`
			}
			json.NewDecoder(r.Body).Decode(&req)
			json.NewEncoder(w).Encode(map[string]any{"missing": req.SHA})
		case r.Method == "PUT" && strings.HasPrefix(path, "/v1/sync/blobs/"):
			blobs.Add(1)
			w.WriteHeader(200)
		case r.Method == "POST" && strings.HasSuffix(path, "/revisions"):
			if conflict.Load() {
				w.WriteHeader(http.StatusConflict)
				w.Write([]byte(`{"error":"revision_conflict"}`))
				return
			}
			var req struct {
				Parent  int
				Entries []cloister.Entry
			}
			json.NewDecoder(r.Body).Decode(&req)
			if len(req.Entries) != 1 || req.Entries[0].Path != "note.txt" || req.Parent != int(commits.Load()) {
				t.Errorf("unexpected manifest: %+v", req)
			}
			json.NewEncoder(w).Encode(map[string]int32{"revision": commits.Add(1)})
		default:
			t.Errorf("unexpected request %s %s", r.Method, path)
			http.Error(w, "unexpected", 400)
		}
	}))
	dir, _ := filepath.EvalSymlinks(t.TempDir())
	write := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("note.txt", "first")
	write(".env", "excluded")
	if err := os.Mkdir(filepath.Join(dir, ".git"), 0700); err != nil {
		t.Fatal(err)
	}
	write(".git/config", "excluded")
	ws := alcove.Workspace{ID: "mine", Dir: dir, Name: "Local", Owner: "personal"}
	h.ws = []alcove.Workspace{ws}
	c.WorkspaceEvent("created", ws)
	if c.Page()["localBackupOrg"] != "org_t" {
		t.Fatal("missing capability")
	}
	ctx := context.Background()
	if err := c.addBackup(ctx, ws.ID, dir, "wrong"); err == nil {
		t.Fatal("accepted wrong org")
	}
	args, _ := json.Marshal(map[string]any{"values": map[string]string{"dir": dir, "org": "org_t"}})
	if err := c.UIAction(ctx, SettingsID, "backup_local:mine", args); err != nil {
		t.Fatal(err)
	}
	if commits.Load() != 1 || blobs.Load() != 1 || h.owner("mine") != PluginName {
		t.Fatal("missing initial backup")
	}
	if err := c.UIAction(ctx, SettingsID, "backup_now:mine", nil); err != nil || commits.Load() != 1 {
		t.Fatal("unmodified files were committed", err)
	}
	if err := c.markWorkspace(ctx, ws.ID, "new:internal"); err == nil {
		t.Fatal("converted backup to managed")
	}
	c.mu.Lock()
	id := c.st.Backups["mine"].CloudID
	c.gw[id] = cloister.GatewayGrant{GatewayToken: "test", GatewayURL: "http://gateway.example", ExpiresAt: time.Now().Add(time.Hour)}
	c.mu.Unlock()
	if env, provider := c.LaunchHook(ctx, "mine"); provider == nil || env[EnvWorkspace] != id || env[EnvReadOnly] != "" {
		t.Fatal("missing team route")
	}
	write("note.txt", "changed locally")
	c.WorkspaceEvent("idle", ws)
	eventually(t, "idle backup", func() bool { return commits.Load() == 2 })
	conflict.Store(true)
	write("note.txt", "keep my changes")
	if err := c.backupNow(ctx, "mine"); err == nil || !strings.Contains(err.Error(), "云端版本已变更") {
		t.Fatalf("conflict: %v", err)
	}
	c.mu.Lock()
	revision := c.st.Backups["mine"].Revision
	c.mu.Unlock()
	if revision != 2 {
		t.Fatal("conflict advanced revision")
	}
	c.wipe("设备已撤销")
	eventually(t, "backup detached", func() bool { return h.owner("mine") != PluginName })
	if b, err := os.ReadFile(filepath.Join(dir, "note.txt")); err != nil || string(b) != "keep my changes" {
		t.Fatal("source lost")
	}
}

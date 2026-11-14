package core

// Fetching the member's own data after leaving the organization (Charter
// ADR 0004). How it can go wrong, written down before the code:
//
//  1. The export is not there yet when the device is wiped: Cloister
//     writes it after the departure. A "no export" answer must be retried.
//  2. There never is one (policy says destroy, or the device was revoked
//     on its own): the retries must end and the token must go.
//  3. Cloister refuses the token (401): no retry, the token goes.
//  4. The sidecar restarts between the wipe and the export: what is owed
//     must be in the state file, and the next start picks it up.
//  5. A second wipe while one export is still owed must not lose the
//     first (joining again does not reset the state; only a wipe does).
//  6. A device that was never approved holds a refresh token too, but has
//     no data in the organization: nothing is kept for it.
//  7. The download breaks half way: no file may appear under its final
//     name, and nothing is dropped.
//  8. The archive of the bot workspace fails after the records were
//     saved: the records stay, only the archive is fetched again.
//  9. The wipe keeps a credential it otherwise forgets: it must leave the
//     state file once the export is fetched or given up.
// 10. The notice saying where the files are must survive later wipes.

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const fakeExport = `{"org_user_id":"u1","created_at":"2026-11-13T08:00:00.000Z","has_workspace":true,"export":{"bot":{"triggers":[{"text":"记住我喜欢喝美式"}]}}}`

// joinedAndApproved is a Core in an org, connected.
func joinedAndApproved(t *testing.T, cfg Config) (*Core, *fakeCloister, *fakeHost) {
	t.Helper()
	c, fc, h, _ := setup(t, cfg)
	fc.with(func() { fc.approved = true })
	join(t, c, fc, h)
	eventually(t, "policy applied", func() bool { return h.policy() != "" })
	return c, fc, h
}

func pending(c *Core) []PendingExport {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]PendingExport(nil), c.st.Exports...)
}

// exported lists the files under DataDir/exports, relative to it.
func exported(t *testing.T, c *Core) []string {
	t.Helper()
	root := filepath.Join(c.cfg.DataDir, exportDirName)
	var out []string
	filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() {
			rel, _ := filepath.Rel(root, p)
			out = append(out, filepath.ToSlash(rel))
		}
		return nil
	})
	return out
}

func stateFile(t *testing.T, c *Core) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(c.cfg.DataDir, StateFile))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// exportNotice is the inbox item telling the person where the export is.
func exportNotice(h *fakeHost) (string, string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for id, it := range h.items {
		if strings.HasPrefix(id, exportNoticePrefix) {
			return id, it.Text
		}
	}
	return "", ""
}

func TestExportFetchedAfterLeave(t *testing.T) {
	c, fc, h := joinedAndApproved(t, Config{ExportRetry: 10 * time.Millisecond})
	var last string
	fc.with(func() {
		fc.export, fc.exportWS, fc.exportAfter, last = []byte(fakeExport), []byte("gzip-bytes"), 2, fc.refresh
	})
	if err := c.UIAction(context.Background(), SettingsID, "leave", nil); err != nil {
		t.Fatal(err)
	}
	// (1) two "not yet" answers, then the export; (8/9) nothing owed afterwards.
	eventually(t, "the export fetched", func() bool { return len(pending(c)) == 0 && len(exported(t, c)) == 2 })
	files := exported(t, c)
	dir := filepath.Join(c.cfg.DataDir, exportDirName, filepath.Dir(files[0]))
	rec, _ := os.ReadFile(filepath.Join(dir, "export.json"))
	ws, _ := os.ReadFile(filepath.Join(dir, "bot-workspace.tar.gz"))
	if string(rec) != fakeExport || string(ws) != "gzip-bytes" {
		t.Fatalf("files %v: records %q, workspace %q", files, rec, ws)
	}
	for _, f := range []string{"export.json", "bot-workspace.tar.gz"} {
		if st, err := os.Stat(filepath.Join(dir, f)); err != nil || st.Mode().Perm() != 0o600 {
			t.Fatalf("%s: %v %v", f, st.Mode(), err)
		}
	}
	if st, _ := os.Stat(dir); st.Mode().Perm() != 0o700 {
		t.Fatalf("export folder mode %v", st.Mode())
	}
	fc.with(func() {
		if fc.exportCalls != 3 {
			t.Errorf("export requests: %d, want 3 (two before it existed)", fc.exportCalls)
		}
		for _, tok := range fc.exportTokens {
			if tok != last || tok == "" {
				t.Errorf("presented %q, want the membership's last refresh token", tok)
			}
		}
	})
	// (9) the credential kept through the wipe is gone from disk.
	if s := stateFile(t, c); strings.Contains(s, `"token"`) || strings.Contains(s, `"exports"`) {
		t.Fatalf("state file still holds the export credential: %s", s)
	}
	// (10) the person is told where the files are, in a notice a wipe keeps.
	eventually(t, "the notice", func() bool { _, text := exportNotice(h); return strings.Contains(text, dir) })
	id, text := exportNotice(h)
	if !strings.HasPrefix(id, wipePrefix) || !strings.Contains(text, "export.json") || !strings.Contains(text, "bot-workspace.tar.gz") {
		t.Fatalf("notice %s: %s", id, text)
	}
}

func TestExportWithoutWorkspaceArchive(t *testing.T) {
	c, fc, h := joinedAndApproved(t, Config{ExportRetry: 10 * time.Millisecond})
	fc.with(func() {
		fc.export = []byte(strings.Replace(fakeExport, `"has_workspace":true`, `"has_workspace":false`, 1))
	})
	if err := c.UIAction(context.Background(), SettingsID, "leave", nil); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the export fetched", func() bool { return len(pending(c)) == 0 && len(exported(t, c)) == 1 })
	eventually(t, "the notice", func() bool { _, text := exportNotice(h); return text != "" })
	if _, text := exportNotice(h); strings.Contains(text, "bot-workspace") {
		t.Fatalf("the notice names an archive that was not fetched: %s", text)
	}
	fc.with(func() {
		if len(fc.exportTokens) != 1 {
			t.Errorf("requests: %v, want only the export itself", fc.exportTokens)
		}
	})
}

// (2) Nothing was exported: the retries end after the window and the token goes.
func TestExportNeverThere(t *testing.T) {
	c, fc, h := joinedAndApproved(t, Config{ExportRetry: 5 * time.Millisecond, ExportWindow: 80 * time.Millisecond})
	if err := c.UIAction(context.Background(), SettingsID, "leave", nil); err != nil {
		t.Fatal(err)
	}
	if len(pending(c)) != 1 {
		t.Fatalf("after leaving: %+v", pending(c))
	}
	eventually(t, "given up", func() bool { return len(pending(c)) == 0 })
	var calls int
	fc.with(func() { calls = fc.exportCalls })
	if calls < 2 {
		t.Fatalf("gave up after %d request(s); a first \"no export\" must be retried", calls)
	}
	if s := stateFile(t, c); strings.Contains(s, `"exports"`) {
		t.Fatalf("state file: %s", s)
	}
	if id, _ := exportNotice(h); id != "" || len(exported(t, c)) != 0 {
		t.Fatalf("notice %q, files %v", id, exported(t, c))
	}
	time.Sleep(50 * time.Millisecond)
	fc.with(func() {
		if fc.exportCalls != calls {
			t.Errorf("still asking after giving up: %d → %d", calls, fc.exportCalls)
		}
	})
}

// (3) A refused token is not retried.
func TestExportRefused(t *testing.T) {
	c, fc, _ := joinedAndApproved(t, Config{ExportRetry: 5 * time.Millisecond})
	fc.with(func() { fc.export, fc.exportDenied = []byte(fakeExport), true })
	if err := c.UIAction(context.Background(), SettingsID, "leave", nil); err != nil {
		t.Fatal(err)
	}
	eventually(t, "dropped", func() bool { return len(pending(c)) == 0 })
	time.Sleep(50 * time.Millisecond)
	fc.with(func() {
		if fc.exportCalls != 1 {
			t.Errorf("export requests: %d, want 1", fc.exportCalls)
		}
	})
	if len(exported(t, c)) != 0 {
		t.Fatalf("files %v", exported(t, c))
	}
}

// (4) What is owed survives a restart of the sidecar.
func TestExportSurvivesRestart(t *testing.T) {
	c, fc, h := joinedAndApproved(t, Config{ExportRetry: time.Hour})
	fc.with(func() {
		fc.export, fc.exportAfter = []byte(strings.Replace(fakeExport, `"has_workspace":true`, `"has_workspace":false`, 1)), 1
	})
	if err := c.UIAction(context.Background(), SettingsID, "leave", nil); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the first try", func() bool { n := 0; fc.with(func() { n = fc.exportCalls }); return n == 1 })
	c.Close()
	if s := stateFile(t, c); !strings.Contains(s, `"exports"`) {
		t.Fatalf("nothing owed in the state file: %s", s)
	}
	cfg := c.cfg
	c2, err := New(cfg, h)
	if err != nil {
		t.Fatal(err)
	}
	c2.Start()
	t.Cleanup(c2.Close)
	eventually(t, "fetched after the restart", func() bool { return len(pending(c2)) == 0 && len(exported(t, c2)) == 1 })
}

// (5) A second wipe keeps the export the first one still owes.
// (6) A device that was never approved has nothing to fetch.
func TestExportKeptAcrossWipesAndNotForPendingDevices(t *testing.T) {
	c, fc, h, _ := setup(t, Config{ExportRetry: time.Hour})
	join(t, c, fc, h) // not approved
	if err := c.UIAction(context.Background(), SettingsID, "leave", nil); err != nil {
		t.Fatal(err)
	}
	if p := pending(c); len(p) != 0 {
		t.Fatalf("a device that was never approved keeps %+v", p)
	}
	c.mu.Lock()
	c.st.Exports = []PendingExport{{Server: "http://127.0.0.1:1", Token: "rt_old", Since: time.Now()}}
	c.st.DeviceState, c.st.RefreshToken = "approved", "rt_new"
	c.mu.Unlock()
	c.wipe("again")
	p := pending(c)
	if len(p) != 2 || p[0].Token != "rt_old" || p[1].Token != "rt_new" || p[1].Server != fc.srv.URL {
		t.Fatalf("after a second wipe: %+v", p)
	}
}

// (7) A download that breaks leaves no file under its final name; (8) the
// records are kept while only the archive is fetched again.
func TestExportBrokenDownloads(t *testing.T) {
	c, fc, _ := joinedAndApproved(t, Config{ExportRetry: 10 * time.Millisecond})
	fc.with(func() { fc.export = []byte(fakeExport) }) // has_workspace, but the archive answers 404 for now
	var broken atomic.Int32
	real := fc.srv.Config.Handler
	fc.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/access/export" && broken.Load() < 2 {
			broken.Add(1)
			// Promise more than is sent, then cut the connection.
			w.Header().Set("Content-Length", "4096")
			w.Write([]byte(`{"org_user_id":"u1"`))
			if hj, ok := w.(http.Hijacker); ok {
				conn, _, _ := hj.Hijack()
				conn.Close()
			}
			return
		}
		real.ServeHTTP(w, r)
	})
	if err := c.UIAction(context.Background(), SettingsID, "leave", nil); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the records saved", func() bool { f := exported(t, c); return len(f) == 1 && strings.HasSuffix(f[0], "/export.json") })
	if n := broken.Load(); n != 2 {
		t.Fatalf("broken downloads: %d", n)
	}
	rec, _ := os.ReadFile(filepath.Join(c.cfg.DataDir, exportDirName, exported(t, c)[0]))
	var v map[string]any
	if json.Unmarshal(rec, &v) != nil || string(rec) != fakeExport {
		t.Fatalf("records after two cut downloads: %q", rec)
	}
	// The archive is missing in Cloister for now: still owed, records untouched.
	if p := pending(c); len(p) != 1 || p[0].Dir == "" {
		t.Fatalf("owed while the archive is missing: %+v", p)
	}
	var before int
	fc.with(func() { before = fc.exportCalls; fc.exportWS = []byte("gzip-bytes") })
	eventually(t, "the archive fetched", func() bool { return len(pending(c)) == 0 && len(exported(t, c)) == 2 })
	fc.with(func() {
		if fc.exportCalls != before {
			t.Errorf("the records were fetched again for the archive: %d → %d", before, fc.exportCalls)
		}
	})
}

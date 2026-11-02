package core

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSafeDir(t *testing.T) {
	home, _ := os.UserHomeDir()
	for _, d := range []string{"/", home, filepath.Dir(home), "/tmp"} {
		if safeDir(d) == nil {
			t.Errorf("safeDir(%q) allowed", d)
		}
	}
	if err := safeDir(filepath.Join(t.TempDir(), "ws")); err != nil {
		t.Errorf("a workspace folder refused: %v", err)
	}
}

func TestScan(t *testing.T) {
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "a", "b"), 0o755)
	os.WriteFile(filepath.Join(dir, "a", "b", "x.txt"), []byte("x"), 0o644)
	os.WriteFile(filepath.Join(dir, "run.sh"), []byte("#!/bin/sh\n"), 0o755)
	os.Symlink("run.sh", filepath.Join(dir, "link"))
	big, _ := os.Create(filepath.Join(dir, "big.bin"))
	big.Truncate(MaxSyncFile + 1)
	big.Close()
	files, skipped, err := scan(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 2 || files["a/b/x.txt"].SHA256 != "2d711642b726b04401627ca9fbac32f5c8530fb1903cc4db02258717921a4881" || len(skipped) != 1 || skipped[0] != "big.bin" {
		t.Fatalf("scan: %v skipped %v", files, skipped)
	}
	if _, ok := files["link"]; ok {
		t.Fatal("symlink synced")
	}
	// Unchanged size and mtime reuse the earlier digest.
	prev := map[string]FileState{"a/b/x.txt": files["a/b/x.txt"]}
	fake := prev["a/b/x.txt"]
	fake.SHA256 = "cached"
	prev["a/b/x.txt"] = fake
	again, _, _ := scan(dir, prev)
	if again["a/b/x.txt"].SHA256 != "cached" || !sameFiles(files, files) || sameFiles(files, again) {
		t.Fatalf("rescan: %v", again)
	}
	if es := entries(files); len(es) != 2 || es[0].Path != "a/b/x.txt" {
		t.Fatalf("entries: %v", es)
	}
}

func TestSafeTargetAndAtomicWrite(t *testing.T) {
	dir, outside := t.TempDir(), t.TempDir()
	os.Symlink(outside, filepath.Join(dir, "data"))
	if err := safeTarget(dir, filepath.Join(dir, "data", "notes.txt")); err == nil {
		t.Fatal("a path through a symlinked directory was allowed")
	}
	if err := safeTarget(dir, filepath.Join(dir, "a", "b", "c.txt")); err != nil {
		t.Fatalf("a plain nested path refused: %v", err)
	}
	// A workspace file that happens to look like an old temp name survives.
	p := filepath.Join(dir, "x.md")
	os.WriteFile(p+".cloister-tmp", []byte("mine"), 0o644)
	if err := writeFileAtomic(p, []byte("new"), 0o644); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(p + ".cloister-tmp"); string(b) != "mine" {
		t.Fatalf("unrelated file clobbered: %q", b)
	}
	if b, _ := os.ReadFile(p); string(b) != "new" {
		t.Fatalf("written: %q", b)
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), tmpPrefix) {
			t.Fatalf("temp file left: %s", e.Name())
		}
	}
}

func TestMoveAsideNeverReplaces(t *testing.T) {
	d := t.TempDir()
	for i, body := range []string{"one", "two", "three"} {
		p := filepath.Join(d, "a.md")
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := moveAside(p, filepath.Join(d, "a.本机修改-x"), ".md"); err != nil {
			t.Fatalf("move %d: %v", i, err)
		}
	}
	for name, want := range map[string]string{"a.本机修改-x.md": "one", "a.本机修改-x-2.md": "two", "a.本机修改-x-3.md": "three"} {
		if b, _ := os.ReadFile(filepath.Join(d, name)); string(b) != want {
			t.Fatalf("%s = %q, want %q", name, b, want)
		}
	}
	if err := os.MkdirAll(filepath.Join(d, "dir", "x"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(d, "dir.本机修改-x"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := moveAside(filepath.Join(d, "dir"), filepath.Join(d, "dir.本机修改-x"), ""); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(d, "dir.本机修改-x-2", "x")); err != nil {
		t.Fatal(err)
	}
}

func TestSafeDirRejectsSymlinkRoot(t *testing.T) {
	d := t.TempDir()
	real := filepath.Join(d, "a", "real")
	if err := os.MkdirAll(real, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(d, "a", "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	if err := safeDir(real); err != nil {
		t.Fatal(err)
	}
	if err := safeDir(link); err == nil {
		t.Fatal("symlinked workspace root accepted")
	}
}

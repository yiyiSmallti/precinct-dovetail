package core

// 不变量 CL-7（退出组织删目录的安全前提，workspaces.go:213 safeDir）：
// safeDir(d) 通过 ⇒ os.RemoveAll(d) 不会删掉家目录或家目录里的任何文件，
// 且 d 本身不是符号链接。以真实删除作为判定：每个候选路径都在全新的临时目录树里
// 先调 safeDir，通过则真的 RemoveAll，再检查家目录里的哨兵文件还在。
// 候选路径由 {a, b, link, hl, .., home, x, .} 随机拼接（含经符号链接祖先、
// 指向家目录的链接、".." 回退）。

import (
	"math/rand"
	"os"
	"path/filepath"
	"testing"
)

func TestInvariantSafeDirProtectsHome(t *testing.T) {
	rng := rand.New(rand.NewSource(4))
	segs := []string{"a", "b", "link", "hl", "..", "home", "x", "."}
	passed, refused := 0, 0
	for i := 0; i < 3000; i++ {
		root := t.TempDir()
		mk := func(p string) { os.MkdirAll(filepath.Join(root, p), 0o755) }
		mk("a/b/x")
		mk("a/home/x")
		home := filepath.Join(root, "a/home")
		os.WriteFile(filepath.Join(home, "sentinel"), []byte("keep"), 0o644)
		os.Symlink(filepath.Join(root, "a"), filepath.Join(root, "link"))
		os.Symlink(home, filepath.Join(root, "a/hl"))
		os.Symlink(home, filepath.Join(root, "a/b/tohome"))
		t.Setenv("HOME", home)

		p := root
		for k := 0; k < 1+rng.Intn(4); k++ {
			p += "/" + segs[rng.Intn(len(segs))]
		}
		if _, err := os.Stat(p); err != nil {
			continue // only existing folders can be marked
		}
		if err := safeDir(p); err != nil {
			refused++
			continue
		}
		passed++
		if fi, err := os.Lstat(p); err == nil && fi.Mode()&os.ModeSymlink != 0 {
			t.Fatalf("%s is a symlink but passed", p)
		}
		os.RemoveAll(p)
		if _, err := os.Stat(filepath.Join(home, "sentinel")); err != nil {
			t.Fatalf("safeDir(%s) passed and removing it removed the home folder's contents", p)
		}
	}
	t.Logf("%d passed, %d refused", passed, refused)
	if passed == 0 || refused == 0 {
		t.Fatal("degenerate sample")
	}
}

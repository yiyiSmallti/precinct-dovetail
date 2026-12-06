package main

// RG-9（原标为 RG-8 的反例，已修复：mirror 的 owner 检查同时比较内容摘要，同一个
// name@version 以不同内容出现两次时拒绝）。原反例：签名索引里同一个 name@version 出现两次（两个 Plugin 条目，或同一条目的
// 两个 Version），内容不同、放在不同的非规范 URL。源仓库 verify 通过；mirror 的
// owner 检查只比较包名，于是第二个文件静默覆盖第一个，mirror 返回 nil，
// 但它产出的仓库 verify 失败。

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/yiyiSmallti/precinct-dovetail/registry/index"
	"github.com/yiyiSmallti/precinct-dovetail/registry/signing"
)

func TestInvariantCexMirrorDuplicateVersionOverwrites(t *testing.T) {
	k := newInvKey(t)
	dir := t.TempDir()
	ix := &index.Index{}
	for i := 0; i < 2; i++ {
		body := invTgz(t, "dup", "1.0.0", fmt.Sprint(i))
		rel := fmt.Sprintf("s%d/dup.tgz", i)
		os.MkdirAll(filepath.Join(dir, "s"+fmt.Sprint(i)), 0o755)
		os.WriteFile(filepath.Join(dir, rel), body, 0o644)
		sha, size, _ := signing.Digest(bytes.NewReader(body))
		os.WriteFile(filepath.Join(dir, rel+".sig"), signing.SignPackage(k.sk, sha).Encode(), 0o644)
		// Built by hand: Index.Add would merge these, another publisher's tooling need not.
		ix.Plugins = append(ix.Plugins, index.Plugin{Name: "dup", Versions: []index.Version{{Version: "1.0.0", SHA256: sha, Size: size, URL: rel, SigURL: rel + ".sig", PublishedAt: "2026-12-01T00:00:00Z"}}})
	}
	ix.Sign(k.sk, time.Now())
	ix.Save(dir)
	if err := verify([]string{dir, "-pub", k.pub}); err != nil {
		t.Fatalf("source should verify: %v", err)
	}
	dst := t.TempDir()
	err := mirror([]string{dir, dst, "-pub", k.pub, "-key", k.key})
	if err != nil {
		return // refusing is the expected behaviour
	}
	if err := verify([]string{dst, "-pub", k.pub}); err != nil {
		t.Fatalf("mirror 返回成功，但产物 verify 失败：%v", err)
	}
}

// The same name@version listed twice with the same contents is no conflict:
// both entries name one file, and the mirror verifies.
func TestInvariantMirrorDuplicateSameContents(t *testing.T) {
	k := newInvKey(t)
	dir := t.TempDir()
	ix := &index.Index{}
	body := invTgz(t, "dup", "1.0.0", "same")
	sha, size, _ := signing.Digest(bytes.NewReader(body))
	for i := 0; i < 2; i++ {
		rel := fmt.Sprintf("s%d/dup.tgz", i)
		os.MkdirAll(filepath.Join(dir, "s"+fmt.Sprint(i)), 0o755)
		os.WriteFile(filepath.Join(dir, rel), body, 0o644)
		os.WriteFile(filepath.Join(dir, rel+".sig"), signing.SignPackage(k.sk, sha).Encode(), 0o644)
		ix.Plugins = append(ix.Plugins, index.Plugin{Name: "dup", Versions: []index.Version{{Version: "1.0.0", SHA256: sha, Size: size, URL: rel, SigURL: rel + ".sig", PublishedAt: "2026-12-01T00:00:00Z"}}})
	}
	ix.Sign(k.sk, time.Now())
	ix.Save(dir)
	if err := verify([]string{dir, "-pub", k.pub}); err != nil {
		t.Fatalf("source should verify: %v", err)
	}
	dst := t.TempDir()
	if err := mirror([]string{dir, dst, "-pub", k.pub, "-key", k.key}); err != nil {
		t.Fatalf("mirror: %v", err)
	}
	if err := verify([]string{dst, "-pub", k.pub}); err != nil {
		t.Fatalf("mirrored repository does not verify: %v", err)
	}
}

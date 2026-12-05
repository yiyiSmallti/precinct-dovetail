//go:build invariants_cex

package pkgfile

// 反例 PK-2（发布端比安装端宽）：dovetail pack/publish 用 Read + Lint 检查包，
// 通过的包应能被 Alcove 安装（ArchivePath 校验每个条目）。Read 去掉"任意"第一段
// 目录且先 path.Clean，所以下列包通过 Read+Lint，却会被 Alcove 整包拒绝：
//   1. 顶层目录不是 package/（如 GitHub 归档的 "x-1.0.0/"）
//   2. 含 ".." 的条目 "package/../../evil" 被当成 "evil"
//   3. 含反斜杠的条目
//   4. FIFO/字符设备等特殊条目被 Read 静默跳过，Alcove 拒绝
//   5. 含空段的条目 "package//package.json"：Read 记为 package.json；Alcove 的
//      ArchivePath 先去掉 "package" 和一个 "/" 再 Clean，得到 "/package.json"，
//      于是 Alcove 认为包里没有 package.json（安装失败）。

import (
	"archive/tar"
	"fmt"
	"testing"
)

func TestInvariantCexReadAcceptsWhatAlcoveRefuses(t *testing.T) {
	cases := map[string][]entry{
		"顶层目录不是 package/": {{"x-1.0.0/package.json", tar.TypeReg, alcoveManifest}, {"x-1.0.0/p.yml", tar.TypeReg, "[]"}},
		"含 .. 的条目":        {{"package/package.json", tar.TypeReg, alcoveManifest}, {"package/p.yml", tar.TypeReg, "[]"}, {"package/../../evil", tar.TypeReg, "x"}},
		"含反斜杠的条目":         {{"package/package.json", tar.TypeReg, alcoveManifest}, {"package/p.yml", tar.TypeReg, "[]"}, {`package/a\b`, tar.TypeReg, "x"}},
		"含空段的条目":          {{"package//package.json", tar.TypeReg, alcoveManifest}, {"package//p.yml", tar.TypeReg, "[]"}},
		"FIFO 条目":         {{"package/package.json", tar.TypeReg, alcoveManifest}, {"package/p.yml", tar.TypeReg, "[]"}, {"package/fifo", tar.TypeFifo, ""}},
	}
	for name, es := range cases {
		p, err := Read(writeTgz(t, es))
		if err != nil {
			continue // refusing is fine
		}
		if probs := Lint(&p.Manifest, p.Files); len(probs) > 0 {
			continue
		}
		alcoveFiles := map[string]bool{}
		var refused error
		for _, e := range es {
			rel, err := alcoveArchivePath(&tar.Header{Name: e.name, Typeflag: e.typ})
			if err != nil {
				refused = err
				break
			}
			alcoveFiles[rel] = true
		}
		if refused == nil && !alcoveFiles["package.json"] {
			refused = fmt.Errorf("Alcove 看到的文件 %v 里没有 package.json", alcoveFiles)
		}
		if refused != nil {
			t.Errorf("%s：Dovetail Read+Lint 通过，Alcove 安装时拒绝：%v", name, refused)
		}
	}
}

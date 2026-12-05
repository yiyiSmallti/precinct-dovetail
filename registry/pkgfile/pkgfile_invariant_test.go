package pkgfile

// 不变量 PK-1（发布端与安装端对包内路径的解释一致，单向）：Alcove 的 ArchivePath
// 接受的普通文件条目，Dovetail 的 Read 把它映射到同一个包内相对路径，所以两边看到的
// 文件集合相同、Lint 检查的 dsh.bundle.patch/sidecar 存在性对 Alcove 也成立。
// 穷举：路径段取自 {package,a,.,..,b.c,"",-}，深度 ≤ 4；含空段（"//"）的名字不在此
// 不变量的成立范围内——那是 PK-2 的第 5 种情形，Read 现在对 Alcove 包直接拒绝。

import (
	"archive/tar"
	"strings"
	"testing"
)

func TestInvariantReadAgreesWithAlcoveOnAcceptedPaths(t *testing.T) {
	segs := []string{"package", "a", ".", "..", "b.c", "", "-"}
	var names []string
	var gen func(prefix string, depth int)
	gen = func(prefix string, depth int) {
		if depth == 0 {
			return
		}
		for _, s := range segs {
			n := s
			if prefix != "" {
				n = prefix + "/" + s
			}
			names = append(names, n)
			gen(n, depth-1)
		}
	}
	gen("", 4)
	checked := 0
	for _, n := range names {
		h := &tar.Header{Name: n, Typeflag: tar.TypeReg}
		rel, err := alcoveArchivePath(h)
		if err != nil || rel == "package.json" || strings.HasSuffix(n, "/") ||
			strings.Contains(n, "//") { // a regular file cannot end in "/" in a tar header; empty segments are refused (PK-2, TestInvariantCexReadAcceptsWhatAlcoveRefuses)
			continue
		}
		f := writeInvTgz(t, []entry{{"package/package.json", tar.TypeReg, alcoveManifest}, {n, tar.TypeReg, "x"}})
		p, err := Read(f)
		if err != nil {
			t.Fatalf("%q: Alcove accepts it, Read refuses: %v", n, err)
		}
		if rel != "." && !p.Files[rel] {
			t.Fatalf("%q: Alcove stores it at %q, Read's files are %v", n, rel, p.Files)
		}
		checked++
	}
	t.Logf("%d accepted paths checked", checked)
}

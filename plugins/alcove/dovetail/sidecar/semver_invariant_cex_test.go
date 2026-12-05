//go:build invariants_cex

package main

import (
	"testing"

	"github.com/Masterminds/semver/v3"

	"github.com/yiyiSmallti/precinct-dovetail/registry/index"
)

// 反例 DV-5（市场侧已修复：best()/newer() 改用 compareVersions，见
// semver_invariant_fixed_test.go 的 TestInvariantMarketComparesNumericPrereleaseByValue）。
// 这里的第一条断言针对第三方库 Masterminds 的 Compare 本身，本仓库改不了，留作记录。
// 原反例：SemVer 2.0.0 §11.4.1 规定纯数字标识符按数值比较。Masterminds 用
// ParseUint 解析，超过 uint64 的数字被当成字母数字按字典序比较。
func TestInvariantCexNumericPrereleaseBeyondUint64(t *testing.T) {
	a := semver.MustParse("1.0.0-99999999999999999999")  // 10^20 - 1
	b := semver.MustParse("1.0.0-100000000000000000000") // 10^20
	if a.Compare(b) >= 0 {
		t.Errorf("Compare(%s, %s) = %d，按 SemVer 应为 -1", a, b, a.Compare(b))
	}
	m := &market{}
	_, newest := m.best(index.Plugin{Versions: []index.Version{{Version: b.Original()}, {Version: a.Original()}}})
	if newest.Version != b.Original() {
		t.Errorf("best() 把 %s 当成最新，应为 %s", newest.Version, b.Original())
	}
}

//go:build invariants_cex

package main

import (
	"testing"

	"github.com/Masterminds/semver/v3"

	"github.com/yiyiSmallti/precinct-dovetail/registry/index"
	alcove "github.com/yiyiSmallti/precinct-dovetail/sdk/alcove-plugin-go"
)

// 反例 DV-4：runs() 的注释说它"只是不让页面提供 Alcove 会拒绝的东西"，即
// runs(v) ⇒ Alcove 接受 v。商店的 inRange 对整个范围打开 IncludePrerelease，
// Alcove 用 npm 规则（同一 || 组里要点名同 major.minor.patch 的预发布）。
// Alcove 自己是预发布版（开发构建默认 "0.1.0-dev"，或 "0.4.1-dev"）时，
// 商店把 host ">=0.4.0" 的版本标成可装，Alcove 安装时以 host-range 拒绝。
func TestInvariantCexRunsImpliesAlcoveAccepts(t *testing.T) {
	var bad [][2]string
	for _, v := range hostVersions {
		for _, r := range rangeDomain {
			ok, err := alcoveSatisfies(v, r)
			if err == nil && !ok && inRange(v, r) {
				bad = append(bad, [2]string{v, r})
			}
		}
	}
	m := &market{hello: alcove.Hello{AlcoveVersion: "0.4.1-dev"}}
	p := index.Plugin{Name: "x", Versions: []index.Version{{Version: "1.0.0", Alcove: &index.HostDecl{Host: ">=0.4.0"}}}}
	fit, _ := m.best(p)
	accept, _ := alcoveSatisfies("0.4.1-dev", ">=0.4.0")
	if fit != nil && !accept {
		t.Errorf("Alcove 0.4.1-dev：商店给出可装版本 %s（host >=0.4.0），Alcove 的 satisfies 返回 false", fit.Version)
	}
	if len(bad) > 0 {
		t.Errorf("穷举域中共 %d 对 (Alcove 版本, 范围) 商店说可运行而 Alcove 拒绝，例如 %v", len(bad), bad[:min(5, len(bad))])
	}
}

// 反例 DV-5：SemVer 2.0.0 §11.4.1 规定纯数字标识符按数值比较。Masterminds 用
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

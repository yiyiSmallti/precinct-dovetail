package main

// 已修复的反例（原来在 semver_invariant_cex_test.go，需要 invariants_cex 标签）。
//
// DV-4：runs() ⇒ Alcove 安装时接受。商店原来的 inRange 对整个范围打开
// IncludePrerelease，Alcove 用 npm 规则（同一 || 组里要点名同 major.minor.patch
// 的预发布）。修法：inRange 按 node-semver 的规则求值（semver.go），npm 不接受的
// 范围（如 "!="）沿用 Alcove 的 Masterminds + 预发布规则。Alcove 自己的
// Satisfies 在少数写法上与 npm 不一致（~0.0.0、带运算符的 *、预发布遇 >1.1，
// precinct-alcove CEX-PKG-2），这里以 npm 的语义为准。
// DV-5（市场侧）：best()/newer() 改用 compareVersions，数字预发布标识符按任意
// 长度的数值比较。
// 见 invariants/dovetail-plugins.md DV-4、DV-5。

import (
	"encoding/json"
	"os"
	"sort"
	"strings"
	"testing"

	"github.com/Masterminds/semver/v3"

	"github.com/yiyiSmallti/precinct-dovetail/registry/index"
	alcove "github.com/yiyiSmallti/precinct-dovetail/sdk/alcove-plugin-go"
)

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

// inRange gives node-semver's answer (satisfies, and validRange for what it
// refuses) on every pair of testdata/npm-satisfies.json. The file was written
// by node-semver itself:
//
//	NODE_PATH=<dir with semver> node -e '
//	  const s=require("semver"),f=require("fs"),d=JSON.parse(f.readFileSync("testdata/npm-satisfies.json"));let r="";
//	  for(const v of d.versions)for(const g of d.ranges){let c;try{c=s.validRange(g)===null?"E":(s.satisfies(v,g)?"T":"F")}catch(e){c="E"}r+=c}
//	  d.npm=r;d.generator="node-semver "+require("semver/package.json").version;f.writeFileSync("testdata/npm-satisfies.json",JSON.stringify(d)+"\n")'
func TestInvariantInRangeMatchesNodeSemver(t *testing.T) {
	b, err := os.ReadFile("testdata/npm-satisfies.json")
	if err != nil {
		t.Fatal(err)
	}
	var d struct {
		Versions, Ranges []string
		NPM, Generator   string
	}
	if err := json.Unmarshal(b, &d); err != nil {
		t.Fatal(err)
	}
	if len(d.NPM) != len(d.Versions)*len(d.Ranges) {
		t.Fatalf("oracle has %d answers for %d pairs", len(d.NPM), len(d.Versions)*len(d.Ranges))
	}
	k, bad := 0, 0
	for _, v := range d.Versions {
		for _, r := range d.Ranges {
			want := d.NPM[k]
			k++
			_, valid := npmRange(r)
			got := byte('E')
			if valid {
				got = map[bool]byte{true: 'T', false: 'F'}[inRange(v, r)]
			}
			if got != want {
				if bad++; bad <= 10 {
					t.Errorf("%s in %q: %c, %s says %c", v, r, got, d.Generator, want)
				}
			}
		}
	}
	if bad > 0 {
		t.Fatalf("%d of %d pairs differ from %s", bad, k, d.Generator)
	}
	t.Logf("%d pairs agree with %s", k, d.Generator)
}

// DV-5 on the market's side: compareVersions orders numeric prerelease
// identifiers past uint64 by value, is a total preorder on versionDomain, and
// agrees with Masterminds' Compare wherever no identifier is past uint64.
func TestInvariantMarketComparesNumericPrereleaseByValue(t *testing.T) {
	a := semver.MustParse("1.0.0-99999999999999999999")  // 10^20 - 1
	b := semver.MustParse("1.0.0-100000000000000000000") // 10^20
	if c := compareVersions(a, b); c != -1 {
		t.Errorf("compareVersions(%s, %s) = %d, want -1", a, b, c)
	}
	m := &market{}
	_, newest := m.best(index.Plugin{Versions: []index.Version{{Version: b.Original()}, {Version: a.Original()}}})
	if newest.Version != b.Original() {
		t.Errorf("best() takes %s for the newest, want %s", newest.Version, b.Original())
	}
	if !newer(b.Original(), a.Original()) || newer(a.Original(), b.Original()) {
		t.Errorf("newer(%s, %s) is wrong", b, a)
	}
	beyond := func(v *semver.Version) bool {
		for _, id := range strings.Split(v.Prerelease(), ".") {
			if allDigits(id) && len(id) >= 20 {
				return true
			}
		}
		return false
	}
	d := versionDomain()
	sort.SliceStable(d, func(i, j int) bool { return compareVersions(d[i], d[j]) < 0 })
	class := make([]int, len(d))
	for i := 1; i < len(d); i++ {
		class[i] = class[i-1]
		if compareVersions(d[i], d[i-1]) != 0 {
			class[i]++
		}
	}
	for i := range d {
		for j := range d {
			c := sgn(compareVersions(d[i], d[j]))
			if want := sgn(class[i] - class[j]); c != want {
				t.Fatalf("compareVersions(%s,%s)=%d, class order says %d", d[i], d[j], c, want)
			}
			if !beyond(d[i]) && !beyond(d[j]) && c != sgn(d[i].Compare(d[j])) {
				t.Fatalf("compareVersions(%s,%s)=%d, Masterminds says %d", d[i], d[j], c, d[i].Compare(d[j]))
			}
		}
	}
}

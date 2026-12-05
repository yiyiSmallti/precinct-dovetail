package main

// 不变量（dovetail market 的版本选择，market.go:296-347）：
//  DV-1 Masterminds Compare 在有限域上是全预序（自反、反对称、传递、完全），
//       且与解析失败无关的版本都能参与比较（穷举证明，域见 versionDomain）。
//  DV-2 Alcove 能接受的，商店不会藏起来：alcoveSatisfies(v,r) ⇒ inRange(v,r)
//       （穷举 hostVersions × rangeDomain）。
//  DV-3 best() 返回的 fit 是 runs() 为真的版本里的最大者，newest 是全部有效版本
//       里的最大者，且 fit ≤ newest；结果与 Versions 的排列顺序无关（按 Compare 相等类）。

import (
	"math/rand"
	"sort"
	"testing"

	"github.com/Masterminds/semver/v3"

	"github.com/yiyiSmallti/precinct-dovetail/registry/index"
	alcove "github.com/yiyiSmallti/precinct-dovetail/sdk/alcove-plugin-go"
)

var preIDs = []string{"0", "1", "2", "10", "01", "a", "b", "alpha", "1a", "-", "a-b",
	"18446744073709551615", "18446744073709551616", "99999999999999999999", "100000000000000000000"}

func versionDomain() []*semver.Version {
	var out []*semver.Version
	for _, mmp := range []string{"0.0.0", "0.0.1", "0.1.0", "1.0.0", "1.0.1", "1.1.0", "10.0.0", "18446744073709551615.0.0"} {
		pres := []string{""}
		for _, a := range preIDs {
			pres = append(pres, a)
			for _, b := range preIDs {
				pres = append(pres, a+"."+b)
			}
		}
		for _, p := range pres {
			for _, meta := range []string{"", "+m"} {
				s := mmp
				if p != "" {
					s += "-" + p
				}
				if v, err := semver.NewVersion(s + meta); err == nil {
					out = append(out, v)
				}
			}
		}
	}
	return out
}

func sgn(x int) int {
	switch {
	case x < 0:
		return -1
	case x > 0:
		return 1
	}
	return 0
}

func TestInvariantCompareTotalPreorder(t *testing.T) {
	d := versionDomain()
	if len(d) < 1000 {
		t.Fatalf("domain too small: %d", len(d))
	}
	// Antisymmetry and reflexivity on every pair.
	for _, a := range d {
		if a.Compare(a) != 0 {
			t.Fatalf("%s not equal to itself", a)
		}
	}
	sort.SliceStable(d, func(i, j int) bool { return d[i].Compare(d[j]) < 0 })
	// Witness of a total preorder: classes of consecutive equal elements, and
	// for every pair Compare agrees with the class order. This implies transitivity.
	class := make([]int, len(d))
	for i := 1; i < len(d); i++ {
		class[i] = class[i-1]
		if d[i].Compare(d[i-1]) != 0 {
			class[i]++
		}
	}
	for i := range d {
		for j := range d {
			if got, want := sgn(d[i].Compare(d[j])), sgn(class[i]-class[j]); got != want {
				t.Fatalf("Compare(%s,%s)=%d, class order says %d", d[i], d[j], got, want)
			}
		}
	}
	t.Logf("%d versions, %d classes, %d pairs checked", len(d), class[len(d)-1]+1, len(d)*len(d))
}

func TestInvariantMarketNeverHidesWhatAlcoveAccepts(t *testing.T) {
	n := 0
	for _, v := range hostVersions {
		for _, r := range rangeDomain {
			ok, err := alcoveSatisfies(v, r)
			if err != nil {
				continue
			}
			n++
			if ok && !inRange(v, r) {
				t.Fatalf("Alcove accepts %s in %q but the market's inRange says no", v, r)
			}
		}
	}
	t.Logf("%d (version, range) pairs", n)
}

func TestInvariantBestIsMaximal(t *testing.T) {
	rng := rand.New(rand.NewSource(3))
	vers := []string{"0.1.0", "0.2.0", "0.2.0-rc.1", "1.0.0", "1.0.0+b", "1.0.0-0", "1.10.0", "1.9.0", "bogus", "2.0.0-alpha"}
	hosts := []string{"^0.4.0", ">=0.4.0", "<0.4.0", "*", ">=0.5.0", "not a range"}
	for round := 0; round < 3000; round++ {
		m := &market{hello: alcove.Hello{AlcoveVersion: []string{"0.4.0", "0.4.2", "0.5.0"}[rng.Intn(3)], DshVersion: []string{"", "0.3.0"}[rng.Intn(2)]}}
		var p index.Plugin
		for i := 0; i < 1+rng.Intn(6); i++ {
			v := index.Version{Version: vers[rng.Intn(len(vers))]}
			if rng.Intn(5) > 0 {
				v.Alcove = &index.HostDecl{Host: hosts[rng.Intn(len(hosts))]}
			}
			if rng.Intn(3) == 0 {
				v.Engines = map[string]string{"dsh": []string{">=0.3.0", ">=0.4.0"}[rng.Intn(2)]}
			}
			p.Versions = append(p.Versions, v)
		}
		fit, newest := m.best(p)
		check := func(fit, newest *index.Version) {
			for i := range p.Versions {
				v := &p.Versions[i]
				sv, err := semver.NewVersion(v.Version)
				if err != nil {
					continue
				}
				if newest == nil || sv.GreaterThan(semver.MustParse(newest.Version)) {
					t.Fatalf("newest %v below %s", newest, v.Version)
				}
				if m.runs(v) && (fit == nil || sv.GreaterThan(semver.MustParse(fit.Version))) {
					t.Fatalf("fit %v below runnable %s", fit, v.Version)
				}
			}
			if fit != nil {
				if !m.runs(fit) || semver.MustParse(fit.Version).GreaterThan(semver.MustParse(newest.Version)) {
					t.Fatalf("fit %s not runnable or above newest %s", fit.Version, newest.Version)
				}
			}
		}
		check(fit, newest)
		// best returns pointers into p.Versions; copy before reordering it.
		if fit != nil {
			c := *fit
			fit = &c
		}
		if newest != nil {
			c := *newest
			newest = &c
		}
		p.Versions = append([]index.Version(nil), p.Versions...)
		rng.Shuffle(len(p.Versions), func(i, j int) { p.Versions[i], p.Versions[j] = p.Versions[j], p.Versions[i] })
		f2, n2 := m.best(p)
		check(f2, n2)
		same := func(a, b *index.Version) bool {
			return (a == nil) == (b == nil) && (a == nil || semver.MustParse(a.Version).Equal(semver.MustParse(b.Version)))
		}
		if !same(fit, f2) || !same(newest, n2) {
			t.Fatalf("best depends on order")
		}
	}
}

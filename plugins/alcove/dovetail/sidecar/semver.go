package main

// Version ranges as Alcove reads them before it installs: npm's rules
// (node-semver, not loose, prereleases not included). The market only uses
// them to keep the page from offering what Alcove would refuse, so they have
// to give Alcove's answer, not Masterminds' looser one: a prerelease Alcove
// (a development build is "0.1.0-dev") is not in ">=0.4.0".
//
// A range npm does not take ("!=1.0.0", "1.0.0, 2.0.0") is left to
// Masterminds with npm's prerelease rule on top, which is what Alcove's own
// check (precinct-alcove internal/plugins/pkg Satisfies) does with every range.

import (
	"regexp"
	"strconv"
	"strings"

	"github.com/Masterminds/semver/v3"
)

// ver is a version as npm compares it; pre is the prerelease, "" for none.
type ver struct {
	major, minor, patch uint64
	pre                 string
}

func verOf(v *semver.Version) ver { return ver{v.Major(), v.Minor(), v.Patch(), v.Prerelease()} }

// compareVer orders versions by SemVer 2.0.0 §11: numeric prerelease
// identifiers compare as numbers of any length (Masterminds takes those past
// uint64 for alphanumeric ones and so puts 1.0.0-99999999999999999999 above
// 1.0.0-100000000000000000000).
func compareVer(a, b ver) int {
	for _, d := range [][2]uint64{{a.major, b.major}, {a.minor, b.minor}, {a.patch, b.patch}} {
		if d[0] != d[1] {
			if d[0] < d[1] {
				return -1
			}
			return 1
		}
	}
	switch {
	case a.pre == b.pre:
		return 0
	case a.pre == "":
		return 1
	case b.pre == "":
		return -1
	}
	as, bs := strings.Split(a.pre, "."), strings.Split(b.pre, ".")
	for i := 0; i < len(as) && i < len(bs); i++ {
		if c := compareIdent(as[i], bs[i]); c != 0 {
			return c
		}
	}
	return compareInt(len(as), len(bs))
}

// compareVersions is compareVer for parsed versions (build metadata ignored).
func compareVersions(a, b *semver.Version) int { return compareVer(verOf(a), verOf(b)) }

func compareIdent(a, b string) int {
	an, bn := allDigits(a), allDigits(b)
	switch {
	case an && bn:
		a, b = strings.TrimLeft(a, "0"), strings.TrimLeft(b, "0")
		if len(a) != len(b) {
			return compareInt(len(a), len(b))
		}
		return strings.Compare(a, b)
	case an:
		return -1 // numeric identifiers have lower precedence
	case bn:
		return 1
	}
	return strings.Compare(a, b)
}

func allDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return s != ""
}

func compareInt(a, b int) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// inRange reports whether version is in rng. An unparsable version or a
// range neither npm nor Masterminds takes is not.
func inRange(version, rng string) bool {
	v, err := semver.NewVersion(version)
	if err != nil {
		return false
	}
	if sets, ok := npmRange(rng); ok {
		for _, set := range sets {
			if testSet(set, verOf(v)) {
				return true
			}
		}
		return false
	}
	return masterminds(v, rng)
}

// masterminds is Alcove's check of a range npm does not take: Masterminds
// with prereleases admitted only by a "||" set that names a prerelease of the
// same major.minor.patch.
func masterminds(v *semver.Version, rng string) bool {
	c, err := semver.NewConstraint(rng)
	if err != nil {
		return false
	}
	if v.Prerelease() == "" {
		return c.Check(v)
	}
	for _, set := range strings.Split(rng, "||") {
		eligible := false
		for _, m := range prereleaseInRange.FindAllStringSubmatch(set, -1) {
			if pv, err := semver.NewVersion(m[1]); err == nil &&
				pv.Major() == v.Major() && pv.Minor() == v.Minor() && pv.Patch() == v.Patch() {
				eligible = true
			}
		}
		if !eligible {
			continue
		}
		sc, err := semver.NewConstraint(set)
		if err != nil {
			continue
		}
		sc.IncludePrerelease = true
		if sc.Check(v) {
			return true
		}
	}
	return false
}

var prereleaseInRange = regexp.MustCompile(`v?(\d+\.\d+\.\d+-[0-9A-Za-z.-]+)`)

// comparator is one npm comparator after desugaring: op is "", "<", "<=",
// ">" or ">="; any matches every version (and names no prerelease).
type comparator struct {
	op  string
	v   ver
	any bool
}

func (c comparator) test(v ver) bool {
	if c.any {
		return true
	}
	d := compareVer(v, c.v)
	switch c.op {
	case "<":
		return d < 0
	case "<=":
		return d <= 0
	case ">":
		return d > 0
	case ">=":
		return d >= 0
	}
	return d == 0
}

func (c comparator) null() bool { return c.op == "<" && c.v == ver{pre: "0"} }

// testSet is node-semver's testSet: every comparator holds, and a prerelease
// version needs a comparator naming a prerelease of its major.minor.patch.
func testSet(set []comparator, v ver) bool {
	for _, c := range set {
		if !c.test(v) {
			return false
		}
	}
	if v.pre == "" {
		return true
	}
	for _, c := range set {
		if !c.any && c.v.pre != "" && c.v.major == v.major && c.v.minor == v.minor && c.v.patch == v.patch {
			return true
		}
	}
	return false
}

// The regular expressions of node-semver (internal/re.js), strict flavour.
const (
	reNum      = `0|[1-9]\d*`
	reNonNum   = `\d*[a-zA-Z-][a-zA-Z0-9-]*`
	rePreID    = `(?:` + reNonNum + `|` + reNum + `)`
	rePre      = `(?:-(` + rePreID + `(?:\.` + rePreID + `)*))`
	reBuildID  = `[a-zA-Z0-9-]+`
	reBuild    = `(?:\+(` + reBuildID + `(?:\.` + reBuildID + `)*))`
	reFull     = `v?(` + reNum + `)\.(` + reNum + `)\.(` + reNum + `)` + rePre + `?` + reBuild + `?`
	reGTLT     = `((?:<|>)?=?)`
	reXID      = reNum + `|x|X|\*`
	reXPlain   = `[v=\s]*(` + reXID + `)(?:\.(` + reXID + `)(?:\.(` + reXID + `)(?:` + rePre + `)?` + reBuild + `?)?)?`
	reLoosePre = `(?:-?(` + rePreID + `(?:\.` + rePreID + `)*))`
	reLoose    = `[v=\s]*(` + reNum + `)\.(` + reNum + `)\.(` + reNum + `)` + reLoosePre + `?` + reBuild + `?`
)

var (
	npmHyphen     = regexp.MustCompile(`^\s*(` + reXPlain + `)\s+-\s+(` + reXPlain + `)\s*$`)
	npmCompTrim   = regexp.MustCompile(`(\s*)` + reGTLT + `\s*(` + reLoose + `|` + reXPlain + `)`)
	npmTildeTrim  = regexp.MustCompile(`(\s*)(?:~>?)\s+`)
	npmCaretTrim  = regexp.MustCompile(`(\s*)(?:\^)\s+`)
	npmTilde      = regexp.MustCompile(`^(?:~>?)` + reXPlain + `$`)
	npmCaret      = regexp.MustCompile(`^(?:\^)` + reXPlain + `$`)
	npmXRange     = regexp.MustCompile(`^` + reGTLT + `\s*` + reXPlain + `$`)
	npmStar       = regexp.MustCompile(`(<|>)?=?\s*\*`)
	npmBuild      = regexp.MustCompile(reBuild)
	npmGTE0       = regexp.MustCompile(`^\s*>=\s*0\.0\.0\s*$`)
	npmComparator = regexp.MustCompile(`^` + reGTLT + `\s*(` + reFull + `)$`)
	npmSpaces     = regexp.MustCompile(`\s+`)
)

// npmRange parses rng the way node-semver's Range does; ok is false for a
// range npm calls invalid.
func npmRange(rng string) (sets [][]comparator, ok bool) {
	raw := strings.Join(strings.Fields(rng), " ")
	for _, part := range strings.Split(raw, "||") {
		set, ok := npmSet(strings.TrimSpace(part))
		if !ok {
			return nil, false
		}
		sets = append(sets, set)
	}
	if len(sets) > 1 {
		var kept [][]comparator
		for _, s := range sets {
			if !s[0].null() {
				kept = append(kept, s)
			}
		}
		if len(kept) == 0 {
			kept = sets[:1]
		}
		sets = kept
		for _, s := range sets {
			if len(s) == 1 && s[0].any {
				return [][]comparator{s}, true // npm keeps only a set that matches anything
			}
		}
	}
	return sets, true
}

func npmSet(r string) ([]comparator, bool) {
	r = replaceRE(npmHyphen, r, hyphenRange)
	r = npmCompTrim.ReplaceAllString(r, "${1}${2}${3}")
	r = npmTildeTrim.ReplaceAllString(r, "${1}~")
	r = npmCaretTrim.ReplaceAllString(r, "${1}^")
	var parts []string
	for _, c := range strings.Split(r, " ") {
		parts = append(parts, npmComp(c))
	}
	var set []comparator
	for _, c := range npmSpaces.Split(strings.Join(parts, " "), -1) {
		c = npmGTE0.ReplaceAllString(c, "")
		cmp, ok := parseComparator(c)
		if !ok {
			return nil, false
		}
		if cmp.null() {
			return []comparator{cmp}, true
		}
		set = append(set, cmp)
	}
	if len(set) > 1 {
		// "*" next to other comparators adds nothing.
		var kept []comparator
		for _, c := range set {
			if !c.any {
				kept = append(kept, c)
			}
		}
		if len(kept) > 0 {
			set = kept
		}
	}
	return set, true
}

func parseComparator(c string) (comparator, bool) {
	if c == "" {
		return comparator{any: true}, true
	}
	m := npmComparator.FindStringSubmatch(c)
	if m == nil {
		return comparator{}, false
	}
	op := m[1]
	if op == "=" {
		op = ""
	}
	var n [3]uint64
	for i := range n {
		x, err := strconv.ParseUint(m[3+i], 10, 64)
		if err != nil || x > 1<<53-1 { // npm's Number.MAX_SAFE_INTEGER
			return comparator{}, false
		}
		n[i] = x
	}
	return comparator{op: op, v: ver{n[0], n[1], n[2], m[6]}}, true
}

// npmComp is node-semver's parseComparator: build metadata dropped, then
// carets, tildes, x-ranges and stars desugared to plain comparators.
func npmComp(c string) string {
	c = npmBuild.ReplaceAllString(c, "")
	c = eachField(c, func(s string) string { return replaceRE(npmCaret, s, caret) })
	c = eachField(c, func(s string) string { return replaceRE(npmTilde, s, tilde) })
	c = eachField(c, func(s string) string { return replaceRE(npmXRange, strings.TrimSpace(s), xRange) })
	return npmStar.ReplaceAllString(strings.TrimSpace(c), "")
}

func eachField(c string, f func(string) string) string {
	fs := npmSpaces.Split(strings.TrimSpace(c), -1)
	for i := range fs {
		fs[i] = f(fs[i])
	}
	return strings.Join(fs, " ")
}

// replaceRE replaces a whole-string match of re by f(submatches), as a JS
// String.replace with an anchored pattern does; s is kept when re fails.
func replaceRE(re *regexp.Regexp, s string, f func(m []string) string) string {
	m := re.FindStringSubmatch(s)
	if m == nil {
		return s
	}
	return f(m)
}

func isX(id string) bool { return id == "" || id == "x" || id == "X" || id == "*" }

// inc is +id + 1 for an identifier the regular expressions already took
// as a number.
func inc(id string) string {
	n, _ := strconv.ParseUint(id, 10, 64)
	return strconv.FormatUint(n+1, 10)
}

// caret: m = whole, M, m, p, pr, build.
func caret(g []string) string {
	M, m, p, pr := g[1], g[2], g[3], g[4]
	switch {
	case isX(M):
		return ""
	case isX(m):
		return ">=" + M + ".0.0 <" + inc(M) + ".0.0-0"
	case isX(p):
		if M == "0" {
			return ">=" + M + "." + m + ".0 <" + M + "." + inc(m) + ".0-0"
		}
		return ">=" + M + "." + m + ".0 <" + inc(M) + ".0.0-0"
	}
	from := ">=" + M + "." + m + "." + p
	if pr != "" {
		from += "-" + pr
	}
	switch {
	case M == "0" && m == "0":
		return from + " <" + M + "." + m + "." + inc(p) + "-0"
	case M == "0":
		return from + " <" + M + "." + inc(m) + ".0-0"
	}
	return from + " <" + inc(M) + ".0.0-0"
}

func tilde(g []string) string {
	M, m, p, pr := g[1], g[2], g[3], g[4]
	switch {
	case isX(M):
		return ""
	case isX(m):
		return ">=" + M + ".0.0 <" + inc(M) + ".0.0-0"
	case isX(p):
		return ">=" + M + "." + m + ".0 <" + M + "." + inc(m) + ".0-0"
	case pr != "":
		return ">=" + M + "." + m + "." + p + "-" + pr + " <" + M + "." + inc(m) + ".0-0"
	}
	return ">=" + M + "." + m + "." + p + " <" + M + "." + inc(m) + ".0-0"
}

// xRange: whole, gtlt, M, m, p, pr, build.
func xRange(g []string) string {
	ret, gtlt, M, m, p := g[0], g[1], g[2], g[3], g[4]
	xM := isX(M)
	xm := xM || isX(m)
	xp := xm || isX(p)
	if gtlt == "=" && xp {
		gtlt = ""
	}
	switch {
	case xM:
		if gtlt == ">" || gtlt == "<" {
			return "<0.0.0-0" // nothing
		}
		return "*"
	case gtlt != "" && xp:
		if xm {
			m = "0"
		}
		p = "0"
		switch gtlt {
		case ">":
			gtlt = ">="
			if xm {
				M, m = inc(M), "0"
			} else {
				m = inc(m)
			}
		case "<=":
			gtlt = "<"
			if xm {
				M = inc(M)
			} else {
				m = inc(m)
			}
		}
		pr := ""
		if gtlt == "<" {
			pr = "-0"
		}
		return gtlt + M + "." + m + "." + p + pr
	case xm:
		return ">=" + M + ".0.0 <" + inc(M) + ".0.0-0"
	case xp:
		return ">=" + M + "." + m + ".0 <" + M + "." + inc(m) + ".0-0"
	}
	return ret
}

// hyphenRange: whole, from (M m p pr build), to (M m p pr build).
func hyphenRange(g []string) string {
	from, fM, fm, fp := g[1], g[2], g[3], g[4]
	to, tM, tm, tp, tpr := g[7], g[8], g[9], g[10], g[11]
	switch {
	case isX(fM):
		from = ""
	case isX(fm):
		from = ">=" + fM + ".0.0"
	case isX(fp):
		from = ">=" + fM + "." + fm + ".0"
	default:
		from = ">=" + from
	}
	switch {
	case isX(tM):
		to = ""
	case isX(tm):
		to = "<" + inc(tM) + ".0.0-0"
	case isX(tp):
		to = "<" + tM + "." + inc(tm) + ".0-0"
	case tpr != "":
		to = "<=" + tM + "." + tm + "." + tp + "-" + tpr
	default:
		to = "<=" + to
	}
	return strings.TrimSpace(from + " " + to)
}

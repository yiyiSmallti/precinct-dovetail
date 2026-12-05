package main

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/Masterminds/semver/v3"
)

// alcoveSatisfies is a verbatim copy of satisfies in precinct-alcove
// internal/plugins/pkg/pkg.go:355-396 (same Masterminds v3.5.0). Alcove runs it
// on alcove.host and engines.dsh before installing; the copy lets the market's
// pre-check be compared against the consumer without importing an internal package.
func alcoveSatisfies(version, rng string) (bool, error) {
	v, err := semver.NewVersion(version)
	if err != nil {
		return false, fmt.Errorf("version %q: %w", version, err)
	}
	c, err := semver.NewConstraint(rng)
	if err != nil {
		return false, err
	}
	if v.Prerelease() == "" {
		return c.Check(v), nil
	}
	for _, set := range strings.Split(rng, "||") {
		eligible := false
		for _, m := range alcovePrereleaseRe.FindAllStringSubmatch(set, -1) {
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
			return false, err
		}
		sc.IncludePrerelease = true
		if sc.Check(v) {
			return true, nil
		}
	}
	return false, nil
}

var alcovePrereleaseRe = regexp.MustCompile(`v?(\d+\.\d+\.\d+-[0-9A-Za-z.-]+)`)

// rangeDomain and hostVersions span the boundaries that matter: equal, one
// patch/minor/major either side, prereleases of the bound and of a neighbour,
// build metadata, the 0.x caret rules and "||" sets.
var hostVersions = func() []string {
	var out []string
	for _, mmp := range []string{"0.0.0", "0.0.1", "0.1.0", "0.3.9", "0.4.0", "0.4.1", "0.5.0", "1.0.0", "1.2.3", "2.0.0"} {
		out = append(out, mmp)
		for _, pre := range []string{"dev", "rc.1", "rc.2", "0", "alpha"} {
			out = append(out, mmp+"-"+pre)
		}
		out = append(out, mmp+"+b1")
	}
	return out
}()

var rangeDomain = func() []string {
	bounds := []string{"0.0.1", "0.1.0", "0.4.0", "0.4.1", "1.0.0", "1.2.3", "0.4.0-rc.1", "0.4.1-dev", "1.0.0-0", "2.0.0-alpha"}
	var out []string
	for _, b := range bounds {
		for _, op := range []string{"", "=", ">", ">=", "<", "<=", "^", "~", "!="} {
			out = append(out, op+b)
		}
	}
	out = append(out, "*", "0.4.x", "1.x", ">=0.4.0 <0.5.0", ">=0.4.0-0 <0.5.0", "1.0.0 - 2.0.0", "0.4.0-rc.1 - 0.4.1",
		"^0.4.0 || ^1.0.0-0", ">=0.4.1-dev <0.4.2 || 1.x", "~0.4.0-rc.1", "^0.0.1", "<0.4.1-0", ">0.4.0-rc.1 <0.4.0")
	return out
}()

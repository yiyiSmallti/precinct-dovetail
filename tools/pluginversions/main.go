// Command pluginversions fails when a first-party Alcove plugin's package.json
// version is lower than the same plugin on a base branch.
//
// The deadlock this guards against: a build that ships a lower version than one
// already installed makes Alcove keep the installed (higher) version and offers
// no way back, and the market cannot hand the newer build back either. Dovetail
// ships inside Alcove (plugins/alcove/* are packed by the Alcove installer), so
// the gate has to run on the versions in the tree, not only on "dovetail publish".
//
// Usage: go run ./tools/pluginversions [base-ref]   (default origin/main)
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"

	"github.com/Masterminds/semver/v3"
)

type manifest struct {
	Version string `json:"version"`
}

// versionAt reads the package.json at path on a git ref.
func versionAt(ref, path string) (string, error) {
	out, err := exec.Command("git", "show", ref+":"+path).Output()
	if err != nil {
		return "", err
	}
	var m manifest
	if err := json.Unmarshal(out, &m); err != nil {
		return "", err
	}
	return m.Version, nil
}

func main() {
	base := "origin/main"
	if len(os.Args) > 1 {
		base = os.Args[1]
	}
	files, err := filepath.Glob(filepath.Join("plugins", "alcove", "*", "package.json"))
	if err != nil {
		fmt.Fprintln(os.Stderr, "pluginversions:", err)
		os.Exit(2)
	}
	sort.Strings(files)
	failed := false
	for _, path := range files {
		b, err := os.ReadFile(path)
		if err != nil {
			fmt.Fprintln(os.Stderr, "pluginversions:", err)
			os.Exit(2)
		}
		var m manifest
		if err := json.Unmarshal(b, &m); err != nil {
			fmt.Fprintf(os.Stderr, "pluginversions: %s: %v\n", path, err)
			failed = true
			continue
		}
		cur, err := semver.NewVersion(m.Version)
		if err != nil {
			fmt.Printf("%s: version %q is not SemVer; leaving it to the package lint\n", path, m.Version)
			continue
		}
		old, err := versionAt(base, path)
		if err != nil {
			// A plugin that is not on the base branch (a new plugin) has no floor.
			fmt.Printf("%s: not on %s; skipping\n", path, base)
			continue
		}
		prev, err := semver.NewVersion(old)
		if err != nil {
			fmt.Printf("%s: base version %q is not SemVer; skipping\n", path, old)
			continue
		}
		if cur.LessThan(prev) {
			fmt.Printf("FAIL %s: %s is lower than %s on %s\n", path, m.Version, old, base)
			failed = true
		}
	}
	if failed {
		os.Exit(1)
	}
	fmt.Println("plugin versions are not lower than", base)
}

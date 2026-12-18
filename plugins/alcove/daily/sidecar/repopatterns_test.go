package main

import (
	"encoding/json"
	"os"
	"path"
	"strings"
	"testing"
)

// The repository patterns of members' bots match here as in the engine:
// both run bundles/daily-tools/conformance/repo-patterns.json. Each case
// whose patterns have the shape bot.json allows is also checked against
// path.Match itself, so the shared answers are Go's and not a guess.
func TestRepoPatternsAsTheEngine(t *testing.T) {
	b, err := os.ReadFile("../../../../bundles/daily-tools/conformance/repo-patterns.json")
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		Cases []struct {
			Patterns []string `json:"patterns"`
			Repo     string   `json:"repo"`
			Match    bool     `json:"match"`
			Why      string   `json:"why"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(b, &file); err != nil || len(file.Cases) < 30 {
		t.Fatalf("cases: %v (%d)", err, len(file.Cases))
	}
	for _, c := range file.Cases {
		if got := issueRepoMatches(c.Patterns, c.Repo); got != c.Match {
			t.Errorf("%q %s: %v, want %v (%s)", c.Patterns, c.Repo, got, c.Match, c.Why)
		}
		reference := false
		for _, p := range c.Patterns {
			if !issueRepoPattern.MatchString(p) {
				continue
			}
			subject := c.Repo
			if _, name, ok := strings.Cut(c.Repo, "/"); ok && !strings.Contains(p, "/") {
				subject = name
			}
			m, err := path.Match(p, subject)
			reference = reference || err == nil && m
		}
		if reference != c.Match {
			t.Errorf("%q %s: path.Match says %v, the shared case %v (%s)", c.Patterns, c.Repo, reference, c.Match, c.Why)
		}
	}
}

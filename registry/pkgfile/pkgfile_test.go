package pkgfile

import (
	"strings"
	"testing"
)

func TestLintRejectsNonRegistryOptionalAndPeerDeps(t *testing.T) {
	m := &Manifest{Name: "x", Version: "1.0.0", Engines: map[string]string{"dsh": "*"},
		OptionalDependencies: map[string]string{"ext": "git+https://example.invalid/ext.git"},
		PeerDependencies:     map[string]string{"peer": "file:../peer"},
		Dependencies:         map[string]string{"ok": "^1.2.0"}}
	got := strings.Join(Lint(m, nil), "\n")
	for _, want := range []string{"optional dependency ext", "peer dependency peer"} {
		if !strings.Contains(got, want) {
			t.Errorf("lint missed %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "dependency ok") {
		t.Errorf("lint rejected a registry range:\n%s", got)
	}
}

package index

// Version monotonicity and the "index too new" error: the release that bumped
// schemaVersion 1 → 2 left some installs on an older sidecar, and a later
// release at a lower version than one already shipped kept them stuck (the
// host refuses to replace a newer version). These tests pin both guards.

import (
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/yiyiSmallti/precinct-dovetail/registry/pkgfile"
	"github.com/yiyiSmallti/precinct-dovetail/registry/signing"
)

func manifest(name, version string) *pkgfile.Manifest {
	return &pkgfile.Manifest{Name: name, Version: version}
}

func entry(name, version, sha string) Version {
	file := "packages/" + pkgfile.FileName(name, version)
	return Version{Version: version, SHA256: sha, URL: file, SigURL: file + ".sig"}
}

// TestAddRejectsOlderVersion: a new version at or below the highest published
// version is refused, so a release can never regress.
func TestAddRejectsOlderVersion(t *testing.T) {
	ix := &Index{}
	if err := ix.Add(manifest("@precinct/dovetail", "0.1.2"), entry("@precinct/dovetail", "0.1.2", "aa")); err != nil {
		t.Fatal(err)
	}
	for _, older := range []string{"0.1.0", "0.1.1", "0.1.2"} {
		err := ix.Add(manifest("@precinct/dovetail", older), entry("@precinct/dovetail", older, "bb"))
		if err == nil {
			t.Fatalf("%s accepted below the published 0.1.2", older)
		}
		if !strings.Contains(err.Error(), "0.1.2") {
			t.Fatalf("%s: error does not name the published version: %v", older, err)
		}
	}
	if err := ix.Add(manifest("@precinct/dovetail", "0.1.3"), entry("@precinct/dovetail", "0.1.3", "cc")); err != nil {
		t.Fatalf("0.1.3 above 0.1.2 refused: %v", err)
	}
}

// TestAddAllowsRepublishSameVersion: republishing identical bytes is idempotent,
// and the guard must not turn it into a "not newer" error; different bytes at
// the same version are still refused by the existing rule.
func TestAddAllowsRepublishSameVersion(t *testing.T) {
	ix := &Index{}
	if err := ix.Add(manifest("@precinct/daily", "0.1.0-alpha.30"), entry("@precinct/daily", "0.1.0-alpha.30", "aa")); err != nil {
		t.Fatal(err)
	}
	if err := ix.Add(manifest("@precinct/daily", "0.1.0-alpha.30"), entry("@precinct/daily", "0.1.0-alpha.30", "aa")); err != nil {
		t.Fatalf("identical republish refused: %v", err)
	}
	if err := ix.Add(manifest("@precinct/daily", "0.1.0-alpha.30"), entry("@precinct/daily", "0.1.0-alpha.30", "bb")); err == nil {
		t.Fatal("different bytes at the same version accepted")
	}
	// A prerelease bump is a real bump.
	if err := ix.Add(manifest("@precinct/daily", "0.1.0-alpha.31"), entry("@precinct/daily", "0.1.0-alpha.31", "cc")); err != nil {
		t.Fatalf("prerelease bump refused: %v", err)
	}
	if err := ix.Add(manifest("@precinct/daily", "0.1.0-alpha.29"), entry("@precinct/daily", "0.1.0-alpha.29", "dd")); err == nil {
		t.Fatal("older prerelease accepted")
	}
}

// TestEnsureNewerBoundaries pins what the guard compares: the highest existing
// version (not the last listed), SemVer order with build metadata ignored, and
// an existing non-SemVer entry not being used as a floor.
func TestEnsureNewerBoundaries(t *testing.T) {
	// Existing versions not in ascending order: the max, not the last element,
	// is the floor, so 1.5.0 is refused although it is above the listed 1.0.0.
	ix := &Index{Plugins: []Plugin{{Name: "@p/x", Versions: []Version{{Version: "2.0.0"}, {Version: "1.0.0"}}}}}
	if err := ix.Add(manifest("@p/x", "1.5.0"), entry("@p/x", "1.5.0", "aa")); err == nil {
		t.Fatal("1.5.0 accepted although 2.0.0 is published (the guard used the last, not the max)")
	}
	if err := ix.Add(manifest("@p/x", "2.5.0"), entry("@p/x", "2.5.0", "bb")); err != nil {
		t.Fatalf("2.5.0 above the published 2.0.0 refused: %v", err)
	}

	// Build metadata is not part of SemVer precedence: 1.0.0+build.2 is not a
	// bump over 1.0.0+build.1, but 1.0.1+build.2 is.
	ib := &Index{}
	if err := ib.Add(manifest("@p/y", "1.0.0+build.1"), entry("@p/y", "1.0.0+build.1", "aa")); err != nil {
		t.Fatal(err)
	}
	if err := ib.Add(manifest("@p/y", "1.0.0+build.2"), entry("@p/y", "1.0.0+build.2", "bb")); err == nil {
		t.Fatal("1.0.0+build.2 accepted as a bump over 1.0.0+build.1")
	}
	if err := ib.Add(manifest("@p/y", "1.0.1+build.2"), entry("@p/y", "1.0.1+build.2", "cc")); err != nil {
		t.Fatalf("1.0.1+build.2 refused: %v", err)
	}

	// A legacy entry that is not SemVer is skipped rather than treated as a
	// floor, so it cannot block a legitimate bump.
	iw := &Index{Plugins: []Plugin{{Name: "@p/z", Versions: []Version{{Version: "weird"}}}}}
	if err := iw.Add(manifest("@p/z", "0.0.1"), entry("@p/z", "0.0.1", "dd")); err != nil {
		t.Fatalf("a non-SemVer existing version blocked a valid bump: %v", err)
	}
}

// TestVerifySchemaTooNew: an index written by a newer build (a higher
// schemaVersion) is reported as a typed SchemaTooNewError, not a generic one,
// so the reader can tell the user to update the plugin.
func TestVerifySchemaTooNew(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	keys := []signing.PublicKey{{ID: signing.KeyID(pub), Key: pub}}
	for _, sv := range []int{SchemaVersion + 1, 99} {
		ix := &Index{SchemaVersion: sv, Plugins: []Plugin{}, SignedAt: time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC).Format(time.RFC3339)}
		var err error
		ix.KeyID, ix.Signature, err = signing.SignIndex(priv, ix.unsigned())
		if err != nil {
			t.Fatal(err)
		}
		_, err = ix.Verify(keys)
		var tooNew *SchemaTooNewError
		if !errors.As(err, &tooNew) {
			t.Fatalf("schemaVersion %d: err = %v, want *SchemaTooNewError", sv, err)
		}
		if tooNew.Got != sv || tooNew.Max != SchemaVersion {
			t.Fatalf("schemaVersion %d: Got=%d Max=%d", sv, tooNew.Got, tooNew.Max)
		}
	}
}

// TestVerifyCurrentSchema: the current schemaVersion still verifies, so the
// guard above does not reject what this build writes.
func TestVerifyCurrentSchema(t *testing.T) {
	ix, keys, _ := sampleIndex(t)
	if ix.SchemaVersion != SchemaVersion {
		t.Fatalf("signed index schemaVersion %d, want %d", ix.SchemaVersion, SchemaVersion)
	}
	if _, err := ix.Verify(keys); err != nil {
		t.Fatalf("schemaVersion %d index does not verify: %v", SchemaVersion, err)
	}
}

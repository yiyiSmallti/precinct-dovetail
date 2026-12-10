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

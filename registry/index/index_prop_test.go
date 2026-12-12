package index

import (
	"bytes"
	"crypto/ed25519"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Masterminds/semver/v3"

	"github.com/yiyiSmallti/precinct-dovetail/registry/pkgfile"
	"github.com/yiyiSmallti/precinct-dovetail/registry/signing"
	"pgregory.net/rapid"
)

// Property tests generalising fixed bugs; see docs/property-tests.md.

// Names that tend to flatten to the same file name under pkgfile.FileName.
var flatNames = []string{"@acme/tool", "acme-tool", "@acme-tool/x", "acme-tool-x", "@a/b-c", "a-b-c", "@a-b/c", "tool"}

// [B06] Publishing never lets two different packages share a stored file:
// whatever order of publishes, every URL/sigUrl in the index belongs to one
// package; a version is republished only with identical bytes.
func TestProp_IndexAddNeverSharesFiles(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		ix := &Index{}
		type key struct{ name, version string }
		published := map[key]string{} // accepted sha per name@version
		steps := rapid.IntRange(1, 25).Draw(t, "steps")
		for i := 0; i < steps; i++ {
			name := rapid.SampledFrom(flatNames).Draw(t, "name")
			version := rapid.SampledFrom([]string{"1.0.0", "1.0.1", "2.0.0"}).Draw(t, "version")
			sha := rapid.SampledFrom([]string{"aa", "bb"}).Draw(t, "sha")
			file := "packages/" + pkgfile.FileName(name, version)
			err := ix.Add(&pkgfile.Manifest{Name: name, Version: version}, Version{Version: version, SHA256: sha, URL: file, SigURL: file + ".sig"})
			// Oracle: refused iff another name already stores this file, or same name@version with other bytes.
			clash := false
			for k := range published {
				if k.name != name && "packages/"+pkgfile.FileName(k.name, k.version) == file {
					clash = true
				}
			}
			prev, seen := published[key{name, version}]
			// A new version must be strictly newer (semver, build metadata
			// ignored) than every version already published for the name;
			// republishing the same version is not a bump.
			notNewer := false
			if !seen {
				var max *semver.Version
				for k := range published {
					kv, err := semver.NewVersion(k.version)
					if k.name != name || err != nil {
						continue
					}
					if max == nil || kv.GreaterThan(max) {
						max = kv
					}
				}
				if max != nil {
					cv, _ := semver.NewVersion(version)
					notNewer = !cv.GreaterThan(max)
				}
			}
			wantErr := clash || (seen && prev != sha) || notNewer
			if (err != nil) != wantErr {
				t.Fatalf("add %s@%s sha=%s: err=%v, want error=%v (published=%v)", name, version, sha, err, wantErr, published)
			}
			if err == nil {
				published[key{name, version}] = sha
			}
			owner := map[string]string{}
			for _, p := range ix.Plugins {
				for _, v := range p.Versions {
					for _, u := range []string{v.URL, v.SigURL} {
						if o, ok := owner[u]; ok && o != p.Name {
							t.Fatalf("%s is stored by both %s and %s", u, o, p.Name)
						}
						owner[u] = p.Name
					}
				}
			}
		}
	})
}

// extraValue generates a JSON value for a field this version of Dovetail does not know.
func extraValue() *rapid.Generator[any] {
	return rapid.OneOf(
		rapid.Map(rapid.StringMatching(`[ -~]{0,12}`), func(s string) any { return s }),
		rapid.Map(rapid.IntRange(-1000, 1000), func(i int) any { return i }),
		rapid.Map(rapid.Bool(), func(b bool) any { return b }),
		rapid.Map(rapid.SliceOfN(rapid.StringMatching(`[a-z]{0,4}`), 0, 3), func(s []string) any { return s }),
	)
}

type signedDoc struct {
	SchemaVersion int             `json:"schemaVersion"`
	Plugins       json.RawMessage `json:"plugins"`
	SignedAt      string          `json:"signedAt"`
	KeyID         string          `json:"keyId"`
	Signature     string          `json:"signature"`
}

// newerIndex builds index.json as a newer signer would: plugins carry fields
// this version does not decode, and the signature covers them.
func newerIndex(t *rapid.T, priv ed25519.PrivateKey) (file []byte, extras int) {
	var plugins []map[string]any
	for i, n := 0, rapid.IntRange(1, 3).Draw(t, "plugins"); i < n; i++ {
		var versions []map[string]any
		for j, m := 0, rapid.IntRange(1, 3).Draw(t, "versions"); j < m; j++ {
			v := map[string]any{"version": fmt.Sprintf("1.0.%d", j), "sha256": "00", "size": 1, "url": "packages/x", "sigUrl": "packages/x.sig", "publishedAt": "2026-01-01T00:00:00Z"}
			for k, e := 0, rapid.IntRange(0, 2).Draw(t, "vextras"); k < e; k++ {
				v["future"+rapid.StringMatching(`[A-Z][a-z]{0,5}`).Draw(t, "vfield")] = extraValue().Draw(t, "vvalue")
				extras++
			}
			versions = append(versions, v)
		}
		p := map[string]any{"name": fmt.Sprintf("p%d", i), "versions": versions}
		for k, e := 0, rapid.IntRange(0, 2).Draw(t, "pextras"); k < e; k++ {
			p["future"+rapid.StringMatching(`[A-Z][a-z]{0,5}`).Draw(t, "pfield")] = extraValue().Draw(t, "pvalue")
			extras++
		}
		plugins = append(plugins, p)
	}
	raw, _ := json.Marshal(plugins)
	doc := signedDoc{SchemaVersion: SchemaVersion, Plugins: raw, SignedAt: "2026-01-02T00:00:00Z"}
	var err error
	doc.KeyID, doc.Signature, err = signing.SignIndex(priv, struct {
		SchemaVersion int             `json:"schemaVersion"`
		Plugins       json.RawMessage `json:"plugins"`
		SignedAt      string          `json:"signedAt"`
	}{doc.SchemaVersion, doc.Plugins, doc.SignedAt})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.MarshalIndent(doc, "", "  ")
	return append(b, '\n'), extras
}

// [B07 B08] An index signed by a newer signer verifies here even when its
// plugins carry fields this version does not know, the signature still
// covers those fields, and saving the verified index without re-signing
// (a mirror) writes index.json byte for byte and still verifies.
func TestProp_IndexUnknownFieldsSignedAndKept(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(nil)
	keys := []signing.PublicKey{{ID: signing.KeyID(pub), Key: pub}}
	rapid.Check(t, func(t *rapid.T) {
		dir, err := os.MkdirTemp("", "ixprop")
		if err != nil {
			t.Fatal(err)
		}
		defer os.RemoveAll(dir)
		dst := filepath.Join(dir, "mirror")
		os.MkdirAll(dst, 0o755)
		file, extras := newerIndex(t, priv)
		os.WriteFile(filepath.Join(dir, FileName), file, 0o644)
		ix, err := LoadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := ix.Verify(keys); err != nil {
			t.Fatalf("newer index with %d unknown fields does not verify: %v", extras, err)
		}
		if err := ix.Save(dst); err != nil {
			t.Fatal(err)
		}
		saved, _ := os.ReadFile(filepath.Join(dst, FileName))
		if !bytes.Equal(saved, file) {
			t.Fatalf("mirrored index.json differs:\n--- source\n%s\n--- mirror\n%s", file, saved)
		}
		again, err := LoadDir(dst)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := again.Verify(keys); err != nil {
			t.Fatalf("mirrored index does not verify: %v", err)
		}
		if extras > 0 {
			// Tampering with an unknown field must break the signature.
			tampered := strings.Replace(string(file), `"future`, `"futureX`, 1)
			os.WriteFile(filepath.Join(dir, FileName), []byte(tampered), 0o644)
			tix, err := LoadDir(dir)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := tix.Verify(keys); err == nil {
				t.Fatalf("tampered unknown field still verifies")
			}
		}
	})
}

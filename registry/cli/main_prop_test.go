package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/ed25519"
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"testing"
	"time"

	"github.com/yiyiSmallti/precinct-dovetail/registry/index"
	"github.com/yiyiSmallti/precinct-dovetail/registry/pkgfile"
	"github.com/yiyiSmallti/precinct-dovetail/registry/signing"
	"pgregory.net/rapid"
)

// Property tests generalising fixed bugs; see docs/property-tests.md.

func propTgz(name, version string) []byte {
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, f := range []struct{ name, body string }{
		{"package/package.json", `{"name":"` + name + `","version":"` + version + `","engines":{"dsh":"*"},"dsh":{"bundle":{"patch":"./p.yml"}}}`},
		{"package/p.yml", "[]\n"},
	} {
		tw.WriteHeader(&tar.Header{Name: f.name, Mode: 0o644, Size: int64(len(f.body))})
		tw.Write([]byte(f.body))
	}
	tw.Close()
	gz.Close()
	return buf.Bytes()
}

// [B11] Mirroring a signed index whose packages flatten to the same file name
// is refused, and no mirrored package file is ever overwritten by another
// package: every file under packages/ holds the first package that claimed it.
func TestProp_MirrorNeverOverwritesAnotherPackage(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(nil)
	keyDir := t.TempDir()
	os.WriteFile(filepath.Join(keyDir, "k.pub"), []byte(signing.EncodePublic(pub)+"\n"), 0o644)
	os.WriteFile(filepath.Join(keyDir, "k.key"), []byte(base64.StdEncoding.EncodeToString(priv.Seed())+"\n"), 0o600)
	names := []string{"@acme/tool", "acme-tool", "@a/b-c", "a-b-c", "@a-b/c", "solo"}
	stdout := os.Stdout
	devnull, _ := os.Open(os.DevNull)
	defer devnull.Close()
	rapid.Check(t, func(t *rapid.T) {
		src, err := os.MkdirTemp("", "mirror-src")
		if err != nil {
			t.Fatal(err)
		}
		defer os.RemoveAll(src)
		dest, _ := os.MkdirTemp("", "mirror-dst")
		defer os.RemoveAll(dest)
		picked := rapid.SliceOfNDistinct(rapid.SampledFrom(names), 1, len(names), func(s string) string { return s }).Draw(t, "names")
		ix := &index.Index{}
		for i, name := range picked {
			body := propTgz(name, "1.0.0")
			rel := filepath.Join(fmt.Sprintf("d%d", i), pkgfile.FileName(name, "1.0.0"))
			os.MkdirAll(filepath.Join(src, filepath.Dir(rel)), 0o755)
			os.WriteFile(filepath.Join(src, rel), body, 0o644)
			sha, size, _ := signing.Digest(bytes.NewReader(body))
			os.WriteFile(filepath.Join(src, rel+".sig"), signing.SignPackage(priv, sha).Encode(), 0o644)
			m := &pkgfile.Manifest{Name: name, Version: "1.0.0", Engines: map[string]string{"dsh": "*"}}
			if err := ix.Add(m, index.Version{Version: "1.0.0", SHA256: sha, Size: size, URL: filepath.ToSlash(rel), SigURL: filepath.ToSlash(rel) + ".sig", PublishedAt: "2026-01-01T00:00:00Z"}); err != nil {
				t.Fatal(err)
			}
		}
		ix.Sign(priv, time.Now())
		ix.Save(src)

		os.Stdout = devnull
		err = mirror([]string{src, dest, "-pub", filepath.Join(keyDir, "k.pub"), "-key", filepath.Join(keyDir, "k.key")})
		os.Stdout = stdout

		// Oracle: walk order is the signed (sorted) order; the first claimant of a file keeps it.
		sorted := append([]string{}, picked...)
		sort.Strings(sorted)
		first := map[string]string{}
		collide := false
		for _, n := range sorted {
			f := pkgfile.FileName(n, "1.0.0")
			if _, ok := first[f]; ok {
				collide = true
				continue
			}
			first[f] = n
		}
		if collide != (err != nil) {
			t.Fatalf("names %v: collision=%v, mirror err=%v", sorted, collide, err)
		}
		for f, n := range first {
			p, rerr := pkgfile.Read(filepath.Join(dest, "packages", f))
			if rerr != nil {
				if collide {
					continue // a refused mirror may stop before writing everything
				}
				t.Fatalf("%s missing: %v", f, rerr)
			}
			if p.Manifest.Name != n {
				t.Fatalf("packages/%s holds %s, but %s claimed it first", f, p.Manifest.Name, n)
			}
		}
		if _, serr := os.Stat(filepath.Join(dest, "index.json")); collide && serr == nil {
			t.Fatalf("index.json written despite a collision")
		}
	})
}

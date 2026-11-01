package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/yiyiSmallti/precinct-dovetail/registry/index"
	"github.com/yiyiSmallti/precinct-dovetail/registry/pkgfile"
	"github.com/yiyiSmallti/precinct-dovetail/registry/signing"
)

func tgz(t *testing.T, name string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for file, body := range map[string]string{
		"package/package.json": `{"name":"` + name + `","version":"1.0.0","engines":{"dsh":"*"},"dsh":{"bundle":{"patch":"./p.yml"}}}`,
		"package/p.yml":        "[]\n",
	} {
		if err := tw.WriteHeader(&tar.Header{Name: file, Mode: 0o644, Size: int64(len(body))}); err != nil {
			t.Fatal(err)
		}
		tw.Write([]byte(body))
	}
	tw.Close()
	gz.Close()
	return buf.Bytes()
}

// A signed index may keep two names that flatten to one file name at distinct URLs; mirroring must not let one overwrite the other.
func TestMirrorRejectsFlattenedNameCollision(t *testing.T) {
	src, dest := t.TempDir(), t.TempDir()
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	ix := &index.Index{}
	for i, name := range []string{"@acme/tool", "acme-tool"} {
		body := tgz(t, name)
		rel := filepath.Join([]string{"a", "b"}[i], pkgfile.FileName(name, "1.0.0"))
		os.MkdirAll(filepath.Join(src, filepath.Dir(rel)), 0o755)
		os.WriteFile(filepath.Join(src, rel), body, 0o644)
		sha, size, _ := signing.Digest(bytes.NewReader(body))
		os.WriteFile(filepath.Join(src, rel+".sig"), signing.SignPackage(priv, sha).Encode(), 0o644)
		m := &pkgfile.Manifest{Name: name, Version: "1.0.0", Engines: map[string]string{"dsh": "*"}}
		v := index.Version{Version: "1.0.0", SHA256: sha, Size: size, URL: filepath.ToSlash(rel), SigURL: filepath.ToSlash(rel) + ".sig",
			PublishedAt: time.Now().UTC().Format(time.RFC3339)}
		if err := ix.Add(m, v); err != nil {
			t.Fatal(err)
		}
	}
	if err := ix.Sign(priv, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := ix.Save(src); err != nil {
		t.Fatal(err)
	}
	keyDir := t.TempDir()
	os.WriteFile(filepath.Join(keyDir, "k.pub"), []byte(signing.EncodePublic(pub)+"\n"), 0o644)
	os.WriteFile(filepath.Join(keyDir, "k.key"), []byte(base64.StdEncoding.EncodeToString(priv.Seed())+"\n"), 0o600)

	err := mirror([]string{src, dest, "-pub", filepath.Join(keyDir, "k.pub"), "-key", filepath.Join(keyDir, "k.key")})
	if err == nil {
		t.Fatal("mirror should refuse the collision")
	}
	got, err := pkgfile.Read(filepath.Join(dest, "packages", "acme-tool-1.0.0.tgz"))
	if err != nil || got.Manifest.Name != "@acme/tool" {
		t.Fatalf("the first package was overwritten: %v %+v", err, got)
	}
	if _, err := os.Stat(filepath.Join(dest, "index.json")); err == nil {
		t.Fatal("mirror wrote an index despite the collision")
	}
}

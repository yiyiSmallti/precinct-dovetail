package main

import (
	"archive/tar"
	"compress/gzip"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"testing"

	"github.com/yiyiSmallti/precinct-dovetail/registry/pkgfile"
	"github.com/yiyiSmallti/precinct-dovetail/registry/signing"
)

// binary is n bytes that compress about as well as a Go executable (to roughly half).
func binary(seed int64, n int) []byte {
	r := rand.New(rand.NewSource(seed))
	b := make([]byte, n)
	words := make([][]byte, 256)
	for i := range words {
		words[i] = make([]byte, 4+r.Intn(12))
		r.Read(words[i])
	}
	for i := 0; i < n; {
		if r.Intn(2) == 0 {
			i += copy(b[i:], words[r.Intn(len(words))])
		} else {
			b[i] = byte(r.Intn(256))
			i++
		}
	}
	return b
}

// writePackage writes a first-party-shaped package: a manifest, a patch and two sidecar executables of size bytes each.
func writePackage(b *testing.B, dir, name string, size int) string {
	b.Helper()
	file := filepath.Join(dir, pkgfile.FileName(name, "1.0.0"))
	f, err := os.Create(file)
	if err != nil {
		b.Fatal(err)
	}
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	add := func(path string, body []byte) {
		if err := tw.WriteHeader(&tar.Header{Name: "package/" + path, Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
			b.Fatal(err)
		}
		tw.Write(body)
	}
	add("package.json", []byte(`{"name":"`+name+`","version":"1.0.0","engines":{"dsh":"*"},"dsh":{"bundle":{"patch":"./p.yml"}},`+
		`"alcove":{"protocol":1,"host":">=0.1.0","sidecar":{"linux-amd64":"bin/s-linux","windows-amd64":"bin/s.exe"}}}`))
	add("p.yml", []byte("[]\n"))
	add("bin/s-linux", binary(1, size))
	add("bin/s.exe", binary(2, size))
	if err := tw.Close(); err != nil {
		b.Fatal(err)
	}
	gz.Close()
	f.Close()
	return file
}

// market is five signed packages, as D1 publishes, in a static directory; it returns that directory and the key files.
func market(b *testing.B, size int) (site, pub, key string) {
	b.Helper()
	dir := b.TempDir()
	if _, err := signing.Generate(filepath.Join(dir, "k")); err != nil {
		b.Fatal(err)
	}
	var files []string
	for i := range 5 {
		files = append(files, writePackage(b, dir, fmt.Sprintf("@precinct/p%d", i), size))
	}
	site = filepath.Join(dir, "site")
	quiet(b, func() error { return publish(append(files, "-dir", site, "-key", filepath.Join(dir, "k.key"))) })
	return site, filepath.Join(dir, "k.pub"), filepath.Join(dir, "k.key")
}

// quiet runs a command with its progress lines discarded.
func quiet(b *testing.B, run func() error) {
	b.Helper()
	stdout := os.Stdout
	null, _ := os.Open(os.DevNull)
	os.Stdout = null
	defer func() { os.Stdout = stdout; null.Close() }()
	if err := run(); err != nil {
		b.Fatal(err)
	}
}

const benchSize = 8 << 20

// dovetail verify <index-dir>: the index signature, then every package's digest, signature and contents.
func BenchmarkVerifyIndex(b *testing.B) {
	site, pub, _ := market(b, benchSize)
	for b.Loop() {
		quiet(b, func() error { return verify([]string{site, "-pub", pub}) })
	}
}

// dovetail mirror <index-dir> <dest>: verify everything, then copy it into the organisation's directory.
func BenchmarkMirror(b *testing.B) {
	site, pub, _ := market(b, benchSize)
	dest := b.TempDir()
	for b.Loop() {
		quiet(b, func() error { return mirror([]string{site, dest, "-pub", pub}) })
	}
}

// dovetail sign <five packages>.
func BenchmarkSign(b *testing.B) {
	dir := b.TempDir()
	if _, err := signing.Generate(filepath.Join(dir, "k")); err != nil {
		b.Fatal(err)
	}
	var files []string
	for i := range 5 {
		files = append(files, writePackage(b, dir, fmt.Sprintf("@precinct/p%d", i), benchSize))
	}
	for b.Loop() {
		quiet(b, func() error { return sign(append(files, "-key", filepath.Join(dir, "k.key"))) })
	}
}

// dovetail publish <five signed packages> into a fresh directory.
func BenchmarkPublish(b *testing.B) {
	dir := b.TempDir()
	if _, err := signing.Generate(filepath.Join(dir, "k")); err != nil {
		b.Fatal(err)
	}
	var files []string
	for i := range 5 {
		files = append(files, writePackage(b, dir, fmt.Sprintf("@precinct/p%d", i), benchSize))
	}
	quiet(b, func() error { return sign(append(files, "-key", filepath.Join(dir, "k.key"))) })
	for i := 0; b.Loop(); i++ {
		quiet(b, func() error {
			return publish(append(files, "-dir", filepath.Join(dir, fmt.Sprint("site", i)), "-key", filepath.Join(dir, "k.key")))
		})
	}
}

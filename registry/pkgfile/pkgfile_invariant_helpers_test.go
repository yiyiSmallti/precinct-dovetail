package pkgfile

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"
)

// alcoveArchivePath and alcoveSafeRel are verbatim copies of ArchivePath and
// safeRel in precinct-alcove internal/plugins/pkg/pkg.go:398-410 and :466-481:
// the consumer that extracts a package Dovetail's publish/pack accepted.
func alcoveArchivePath(h *tar.Header) (string, error) {
	if !alcoveSafeRel(h.Name) || strings.Contains(h.Name, `\`) || !(h.Name == "package" || strings.HasPrefix(h.Name, "package/")) {
		return "", fmt.Errorf("unsafe archive path %q", h.Name)
	}
	switch h.Typeflag {
	case tar.TypeReg, tar.TypeRegA, tar.TypeDir:
	default:
		return "", fmt.Errorf("unsafe archive entry %q: only regular files and directories are allowed", h.Name)
	}
	rel := strings.TrimPrefix(strings.TrimPrefix(h.Name, "package"), "/")
	rel = path.Clean(rel)
	if rel == "." && h.Typeflag != tar.TypeDir {
		return "", fmt.Errorf("invalid package root %q", h.Name)
	}
	return rel, nil
}

func alcoveSafeRel(p string) bool {
	if p == "" || strings.HasPrefix(p, "/") || strings.HasPrefix(p, `\`) || strings.Contains(p, ":") {
		return false
	}
	for _, part := range strings.FieldsFunc(p, func(r rune) bool { return r == '/' || r == '\\' }) {
		if part == ".." {
			return false
		}
	}
	return true
}

const alcoveManifest = `{"name":"@p/x","version":"1.0.0","engines":{"dsh":">=0.3.0"},"dsh":{"bundle":{"patch":"./p.yml"}},"alcove":{"protocol":1,"host":"^0.4.0"}}`

type entry struct {
	name string
	typ  byte
	body string
}

func writeInvTgz(t testing.TB, entries []entry) string {
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, e := range entries {
		h := &tar.Header{Name: e.name, Mode: 0o644, Typeflag: e.typ}
		if e.typ == tar.TypeReg {
			h.Size = int64(len(e.body))
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		tw.Write([]byte(e.body))
	}
	tw.Close()
	gz.Close()
	f := filepath.Join(t.TempDir(), "p.tgz")
	os.WriteFile(f, buf.Bytes(), 0o644)
	return f
}

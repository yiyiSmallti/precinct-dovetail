package pkgfile

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

// Property tests generalising fixed bugs; see docs/property-tests.md for the
// inventory (fix ids in brackets).

// registrySpec generates dependency specs that resolve from the registry:
// SemVer ranges, unions and dist-tags.
func registrySpec() *rapid.Generator[string] {
	return rapid.OneOf(
		rapid.StringMatching(`\^?~?[0-9]{1,2}\.[0-9]{1,2}\.[0-9]{1,2}(-rc\.[0-9])?`),
		rapid.StringMatching(`>=[0-9]\.[0-9]\.[0-9] <[0-9]\.[0-9]\.[0-9]`),
		rapid.StringMatching(`[0-9]\.x \|\| [0-9]\.x`),
		rapid.SampledFrom([]string{"*", "latest", "next", "", "1", "1.2"}),
	)
}

// nonRegistrySpec generates specs that resolve outside the registry and
// cannot be mirrored: anything with a scheme (":") or a path ("/").
func nonRegistrySpec() *rapid.Generator[string] {
	return rapid.OneOf(
		rapid.Map(rapid.StringMatching(`[a-z]{1,6}`), func(s string) string { return "file:../" + s }),
		rapid.Map(rapid.StringMatching(`[a-z]{1,6}`), func(s string) string { return "link:" + s }),
		rapid.Map(rapid.StringMatching(`[a-z]{1,6}/[a-z]{1,6}`), func(s string) string { return s }),
		rapid.Map(rapid.StringMatching(`[a-z]{1,6}/[a-z]{1,6}`), func(s string) string { return "github:" + s }),
		rapid.Map(rapid.StringMatching(`[a-z]{1,6}`), func(s string) string { return "git+https://x.example/" + s + ".git" }),
		rapid.Map(rapid.StringMatching(`[a-z]{1,6}`), func(s string) string { return "npm:" + s + "@1.0.0" }),
		rapid.Map(rapid.StringMatching(`[a-z]{1,6}`), func(s string) string { return "workspace:" + s }),
		rapid.Map(rapid.StringMatching(`[a-z]{1,6}`), func(s string) string { return "https://x.example/" + s + ".tgz" }),
	)
}

func baseManifest() *Manifest {
	m := &Manifest{Name: "@precinct/x", Version: "1.0.0", Engines: map[string]string{"dsh": "*"}}
	m.Dsh = &struct {
		Bundle *struct {
			Patch string `json:"patch"`
		} `json:"bundle,omitempty"`
	}{Bundle: &struct {
		Patch string `json:"patch"`
	}{Patch: "p.yml"}}
	return m
}

// [B01 B02] Every dependency field that pnpm installs by default (dependencies,
// optionalDependencies, peerDependencies) may only hold registry specs; a
// spec that resolves elsewhere is reported once, whatever field it is in.
func TestProp_LintDependencySpecs(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		m := baseManifest()
		bad := map[string]bool{} // "<field>/<dep>" expected to be reported
		fields := []*map[string]string{&m.Dependencies, &m.OptionalDependencies, &m.PeerDependencies}
		labels := []string{"dependency", "optional dependency", "peer dependency"}
		for i, f := range fields {
			n := rapid.IntRange(0, 4).Draw(t, "n"+labels[i])
			for j := 0; j < n; j++ {
				if *f == nil {
					*f = map[string]string{}
				}
				dep := rapid.StringMatching(`[a-z]{1,8}`).Draw(t, "dep")
				var spec string
				if rapid.Bool().Draw(t, "bad") {
					spec = nonRegistrySpec().Draw(t, "spec")
				} else {
					spec = registrySpec().Draw(t, "spec")
				}
				(*f)[dep] = spec
			}
		}
		for i, f := range fields {
			for dep, spec := range *f {
				if strings.ContainsAny(spec, ":/") {
					bad[labels[i]+"/"+dep] = true
				}
			}
		}
		problems := Lint(m, nil)
		got := map[string]bool{}
		for _, p := range problems {
			for _, l := range labels {
				// "<label> <dep> uses ..." ; the longer labels end with "dependency" too, so match the start.
				if strings.HasPrefix(p, l+" ") {
					dep := strings.Fields(strings.TrimPrefix(p, l+" "))[0]
					got[l+"/"+dep] = true
				}
			}
		}
		for k := range bad {
			if !got[k] {
				t.Fatalf("non-registry spec %s not reported; problems=%q", k, problems)
			}
		}
		for k := range got {
			if !bad[k] {
				t.Fatalf("registry spec %s reported as non-registry; problems=%q", k, problems)
			}
		}
	})
}

// [B03] No lifecycle script that runs on install (preinstall, install,
// postinstall, prepare) is allowed; other scripts are.
func TestProp_LintBannedHooks(t *testing.T) {
	hooks := []string{"preinstall", "install", "postinstall", "prepare", "build", "test", "prepack", "postpack", "lint"}
	banned := map[string]bool{"preinstall": true, "install": true, "postinstall": true, "prepare": true}
	rapid.Check(t, func(t *rapid.T) {
		m := baseManifest()
		m.Scripts = map[string]string{}
		for _, h := range rapid.SliceOfDistinct(rapid.SampledFrom(hooks), func(s string) string { return s }).Draw(t, "scripts") {
			m.Scripts[h] = "node x.js"
		}
		joined := strings.Join(Lint(m, nil), "\n")
		for h := range m.Scripts {
			reported := strings.Contains(joined, "scripts."+h+" ")
			if banned[h] != reported {
				t.Fatalf("script %q: banned=%v reported=%v\n%s", h, banned[h], reported, joined)
			}
		}
	})
}

// [B04] A sidecar path must stay inside the package: absolute, drive-letter,
// backslash or ".." paths are refused, plain relative ones pass the shape check.
func TestProp_LintSidecarPaths(t *testing.T) {
	seg := rapid.StringMatching(`[a-z][a-z0-9_-]{0,6}`)
	rapid.Check(t, func(t *rapid.T) {
		segs := rapid.SliceOfN(seg, 1, 4).Draw(t, "segs")
		unsafe := rapid.IntRange(0, 5).Draw(t, "kind")
		p := strings.Join(segs, "/")
		switch unsafe {
		case 1:
			p = "/" + p
		case 2:
			p = "C:" + strings.ReplaceAll(p, "/", "\\")
		case 3:
			p = strings.ReplaceAll(p, "/", "\\")
			if !strings.Contains(p, "\\") {
				p = "bin\\" + p
			}
		case 4:
			i := rapid.IntRange(0, len(segs)).Draw(t, "at")
			s := append(append(append([]string{}, segs[:i]...), ".."), segs[i:]...)
			p = strings.Join(s, "/")
		case 5:
			p = "bin/../../" + p
		}
		m := baseManifest()
		m.Alcove = &Alcove{Protocol: 1, Host: ">=0.1.0", Sidecar: map[string]string{"linux": p}}
		files := map[string]bool{"p.yml": true, path.Clean(p): true}
		joined := strings.Join(Lint(m, files), "\n")
		refused := strings.Contains(joined, "must be a relative path inside the package")
		if (unsafe != 0) != refused {
			t.Fatalf("sidecar %q: unsafe=%v refused=%v\n%s", p, unsafe != 0, refused, joined)
		}
	})
}

type tarEntry struct {
	name string
	mode int64
	body string
}

func writeTgz(t *rapid.T, file string, entries []tarEntry) {
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	for _, e := range entries {
		if err := tw.WriteHeader(&tar.Header{Name: e.name, Mode: e.mode, Size: int64(len(e.body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		tw.Write([]byte(e.body))
	}
	tw.Close()
	zw.Close()
	if err := os.WriteFile(file, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}

func readTgz(t *rapid.T, file string) map[string]tarEntry {
	f, err := os.Open(file)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	zr, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(zr)
	out := map[string]tarEntry{}
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(tr)
		out[h.Name] = tarEntry{h.Name, h.Mode, string(b)}
	}
}

// [B05] After packing, every program the manifest declares (alcove.sidecar,
// gatehouse.executable) is 0755 in the tarball; every other file keeps its
// mode and every file keeps its bytes.
func TestProp_MarkExecutablesSidecars(t *testing.T) {
	dir := t.TempDir()
	rapid.Check(t, func(t *rapid.T) {
		names := rapid.SliceOfNDistinct(rapid.StringMatching(`(bin/)?[a-z]{1,6}(\.exe)?`), 1, 8, func(s string) string { return s }).Draw(t, "files")
		var entries []tarEntry
		for _, n := range names {
			entries = append(entries, tarEntry{"package/" + n, 0o644, rapid.String().Draw(t, "body")})
		}
		m := &Manifest{Name: "x", Version: "1.0.0", Alcove: &Alcove{Sidecar: map[string]string{}}, Gatehouse: &Gatehouse{Executable: map[string]string{}}}
		for i, n := range names {
			switch rapid.IntRange(0, 2).Draw(t, "decl") {
			case 1:
				m.Alcove.Sidecar[[]string{"linux", "darwin", "windows"}[i%3]+string(rune('a'+i))] = "./" + n
			case 2:
				m.Gatehouse.Executable["linux-amd64"+string(rune('a'+i))] = n
			}
		}
		file := filepath.Join(dir, "p.tgz")
		writeTgz(t, file, entries)
		decl := m.Executables()
		if err := MarkExecutables(file, decl); err != nil {
			t.Fatal(err)
		}
		got := readTgz(t, file)
		for _, e := range entries {
			g, ok := got[e.name]
			if !ok || g.body != e.body {
				t.Fatalf("%s lost or changed", e.name)
			}
			want := int64(0o644)
			if decl[strings.TrimPrefix(e.name, "package/")] {
				want = 0o755
			}
			if g.mode != want {
				t.Fatalf("%s mode %o, want %o (declared=%v)", e.name, g.mode, want, decl)
			}
		}
	})
}

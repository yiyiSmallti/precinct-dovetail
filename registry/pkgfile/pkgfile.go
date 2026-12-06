// Package pkgfile reads and checks Dovetail plugin packages: standard npm .tgz files that follow the dsh plugin
// protocol (Charter ADR 0001), with host-side declarations in the `alcove` or `gatehouse` field.
package pkgfile

import (
	"archive/tar"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"regexp"
	"sort"
	"strings"
)

// Manifest is the subset of package.json Dovetail reads.
type Manifest struct {
	Name         string            `json:"name"`
	Version      string            `json:"version"`
	Description  string            `json:"description,omitempty"`
	Engines      map[string]string `json:"engines,omitempty"`
	Dependencies map[string]string `json:"dependencies,omitempty"`
	// Optional and peer dependencies are installed by default too (pnpm auto-installs peers), so they obey the same rule.
	OptionalDependencies map[string]string `json:"optionalDependencies,omitempty"`
	PeerDependencies     map[string]string `json:"peerDependencies,omitempty"`
	Scripts              map[string]string `json:"scripts,omitempty"`
	Dsh                  *struct {
		Bundle *struct {
			Patch string `json:"patch"`
		} `json:"bundle,omitempty"`
	} `json:"dsh,omitempty"`
	Alcove    *Alcove    `json:"alcove,omitempty"`
	Gatehouse *Gatehouse `json:"gatehouse,omitempty"`
}

// Alcove is the host-side declaration of an Alcove plugin (Alcove SPEC 3.2).
type Alcove struct {
	Protocol     int               `json:"protocol"`
	Host         string            `json:"host"`
	Requires     []string          `json:"requires,omitempty"`
	Capabilities []string          `json:"capabilities,omitempty"`
	Profiles     []string          `json:"profiles,omitempty"`
	Sidecar      map[string]string `json:"sidecar,omitempty"`
	UI           json.RawMessage   `json:"ui,omitempty"`
}

// Gatehouse is the host-side declaration of a Gatehouse plugin (ADR 0001 point 7).
type Gatehouse struct {
	Protocol   int               `json:"protocol"`
	Host       string            `json:"host"`
	Extensions []string          `json:"extensions,omitempty"`
	Executable map[string]string `json:"executable,omitempty"`
}

// Package is a read .tgz: its manifest and the set of files it contains (paths relative to the package root).
type Package struct {
	Manifest Manifest
	Files    map[string]bool
}

// Read opens an npm tarball and returns its package.json and file list.
func Read(file string) (*Package, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return nil, fmt.Errorf("not a gzip tarball: %w", err)
	}
	tr := tar.NewReader(gz)
	p := &Package{Files: map[string]bool{}}
	var manifest []byte
	var entries []*tar.Header // every entry, for the Alcove check below
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("corrupt tarball: %w", err)
		}
		entries = append(entries, h)
		if hasDotDot(h.Name) {
			// Clean would fold "package/../../x" into "../x" and the top
			// directory strip below into "x": an escape, not a package path.
			return nil, fmt.Errorf("unsafe path in tarball: %s", h.Name)
		}
		if h.Typeflag != tar.TypeReg {
			if h.Typeflag == tar.TypeSymlink || h.Typeflag == tar.TypeLink {
				return nil, fmt.Errorf("links are not allowed in packages: %s", h.Name)
			}
			continue
		}
		// npm tarballs put everything under one top-level directory, normally "package/".
		name := path.Clean(h.Name)
		if i := strings.IndexByte(name, '/'); i >= 0 {
			name = name[i+1:]
		}
		if strings.HasPrefix(name, "../") || path.IsAbs(name) {
			return nil, fmt.Errorf("unsafe path in tarball: %s", h.Name)
		}
		p.Files[name] = true
		if name == "package.json" {
			if manifest, err = io.ReadAll(io.LimitReader(tr, 1<<20)); err != nil {
				return nil, err
			}
		}
	}
	if manifest == nil {
		return nil, errors.New("tarball has no package.json")
	}
	if err := json.Unmarshal(manifest, &p.Manifest); err != nil {
		return nil, fmt.Errorf("package.json: %w", err)
	}
	if p.Manifest.Alcove != nil {
		for _, h := range entries {
			if err := alcoveEntry(h); err != nil {
				return nil, err
			}
		}
	}
	return p, nil
}

// alcoveEntry holds an entry of an Alcove plugin package to what Alcove
// accepts when it installs one (precinct-alcove internal/plugins/pkg
// ArchivePath), so pack and publish do not pass a package Alcove refuses
// whole: everything under "package/", no backslash, ":" or "..", only
// regular files and directories. Empty segments ("package//package.json")
// are refused too: Alcove and npm do not agree on where such a file lands.
func alcoveEntry(h *tar.Header) error {
	n := h.Name
	if !(n == "package" || strings.HasPrefix(n, "package/")) || strings.ContainsAny(n, `\:`) || hasDotDot(n) ||
		strings.Contains(strings.TrimSuffix(n, "/"), "//") {
		return fmt.Errorf("alcove package: unsafe archive path %q (entries go under package/, without \\, \":\", \"..\" or empty segments)", n)
	}
	switch h.Typeflag {
	case tar.TypeReg, tar.TypeRegA, tar.TypeDir:
	default:
		return fmt.Errorf("alcove package: archive entry %q is not a regular file or directory", n)
	}
	if path.Clean(strings.TrimPrefix(strings.TrimPrefix(n, "package"), "/")) == "." && h.Typeflag != tar.TypeDir {
		return fmt.Errorf("alcove package: invalid package root %q", n)
	}
	return nil
}

// ReadDir reads package.json of an unpacked package directory (for `pack` pre-checks).
func ReadDir(dir string) (*Manifest, error) {
	b, err := os.ReadFile(path.Join(dir, "package.json"))
	if err != nil {
		return nil, err
	}
	var m Manifest
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, fmt.Errorf("package.json: %w", err)
	}
	return &m, nil
}

var (
	semverRe    = regexp.MustCompile(`^\d+\.\d+\.\d+(-[0-9A-Za-z.-]+)?(\+[0-9A-Za-z.-]+)?$`)
	nameRe      = regexp.MustCompile(`^(@[a-z0-9][a-z0-9._-]*/)?[a-z0-9][a-z0-9._-]*$`)
	bannedHooks = []string{"preinstall", "install", "postinstall", "prepare"}
	// Registry specs only: SemVer ranges and dist-tags. Anything with ":" (git:, file:, npm: aliases, URLs) or "/" (owner/repo,
	// local paths) resolves outside the registry and cannot be mirrored.
	registryDepRe = regexp.MustCompile(`^[0-9A-Za-z^~<>=*.+|\- ]*$`)
)

// Lint checks the manifest rules every Dovetail package must follow. With files == nil only manifest-level rules run.
func Lint(m *Manifest, files map[string]bool) []string {
	var problems []string
	add := func(format string, a ...any) { problems = append(problems, fmt.Sprintf(format, a...)) }
	if !nameRe.MatchString(m.Name) {
		add("name %q is not a valid npm package name", m.Name)
	}
	if !semverRe.MatchString(m.Version) {
		add("version %q is not SemVer", m.Version)
	}
	for _, hook := range bannedHooks {
		if _, ok := m.Scripts[hook]; ok {
			add("scripts.%s is not allowed: first-party packages carry no install scripts (ADR 0001)", hook)
		}
	}
	if files != nil && files["binding.gyp"] {
		add("binding.gyp would trigger an implicit node-gyp install script")
	}
	for _, field := range []struct {
		label string
		deps  map[string]string
	}{{"dependency", m.Dependencies}, {"optional dependency", m.OptionalDependencies}, {"peer dependency", m.PeerDependencies}} {
		names := make([]string, 0, len(field.deps))
		for d := range field.deps {
			names = append(names, d)
		}
		sort.Strings(names)
		for _, d := range names {
			if !registryDepRe.MatchString(field.deps[d]) {
				add("%s %s uses %q; only registry version ranges can be mirrored", field.label, d, field.deps[d])
			}
		}
	}
	// Alcove plugins only carry dsh metadata when they ship a dsh bundle (ADR 0009 决定 4).
	isDsh := m.Dsh != nil || (m.Gatehouse == nil && m.Alcove == nil)
	if isDsh {
		if m.Engines["dsh"] == "" {
			add("engines.dsh is required for a dsh plugin package")
		}
		if m.Dsh == nil || m.Dsh.Bundle == nil || m.Dsh.Bundle.Patch == "" {
			add("dsh.bundle.patch is required so the package can be selected into a profile")
		} else if files != nil && !files[path.Clean(m.Dsh.Bundle.Patch)] {
			add("dsh.bundle.patch %s is not in the package", m.Dsh.Bundle.Patch)
		}
	}
	if a := m.Alcove; a != nil {
		if a.Protocol != 1 {
			add("alcove.protocol must be 1, got %d", a.Protocol)
		}
		if a.Host == "" {
			add("alcove.host (Alcove version range) is required")
		}
		for platform, bin := range a.Sidecar {
			if path.IsAbs(bin) || strings.HasPrefix(bin, "/") || strings.Contains(bin, "\\") || strings.Contains(bin, ":") || hasDotDot(bin) {
				add("alcove.sidecar.%s %q must be a relative path inside the package", platform, bin)
				continue
			}
			if files != nil && !files[path.Clean(bin)] {
				add("alcove.sidecar.%s %s is not in the package", platform, bin)
			}
		}
	}
	if g := m.Gatehouse; g != nil {
		if g.Protocol != 1 {
			add("gatehouse.protocol must be 1, got %d", g.Protocol)
		}
		if g.Host == "" {
			add("gatehouse.host (Gatehouse version range) is required")
		}
		if len(g.Executable) == 0 {
			add("gatehouse.executable is required")
		}
		for platform, bin := range g.Executable {
			if files != nil && !files[path.Clean(bin)] {
				add("gatehouse.executable.%s %s is not in the package", platform, bin)
			}
		}
	}
	return problems
}

// FileName is the canonical file name of a package.
func FileName(name, version string) string {
	return strings.NewReplacer("@", "", "/", "-").Replace(name) + "-" + version + ".tgz"
}

func hasDotDot(p string) bool {
	for _, seg := range strings.Split(p, "/") {
		if seg == ".." {
			return true
		}
	}
	return false
}

// Executables lists the package-relative paths the manifest declares as
// programs a host starts: alcove.sidecar and gatehouse.executable values.
func (m *Manifest) Executables() map[string]bool {
	out := map[string]bool{}
	if m.Alcove != nil {
		for _, p := range m.Alcove.Sidecar {
			out[path.Clean(p)] = true
		}
	}
	if m.Gatehouse != nil {
		for _, p := range m.Gatehouse.Executable {
			out[path.Clean(p)] = true
		}
	}
	return out
}

// MarkExecutables rewrites the tarball at file so the given package-relative
// paths are mode 0755. npm and pnpm pack every file as 0644 except those
// named in package.json "bin", and pnpm installs files with the mode the
// tarball gives them, so a sidecar packed as is cannot be started.
func MarkExecutables(file string, paths map[string]bool) error {
	if len(paths) == 0 {
		return nil
	}
	in, err := os.Open(file)
	if err != nil {
		return err
	}
	defer in.Close()
	zr, err := gzip.NewReader(in)
	if err != nil {
		return err
	}
	tmp := file + ".tmp"
	out, err := os.Create(tmp)
	if err != nil {
		return err
	}
	defer os.Remove(tmp)
	zw := gzip.NewWriter(out)
	tr, tw := tar.NewReader(zr), tar.NewWriter(zw)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			out.Close()
			return err
		}
		rel := strings.TrimPrefix(h.Name, "package/")
		if h.Typeflag == tar.TypeReg && paths[path.Clean(rel)] {
			h.Mode = 0o755
		}
		if err := tw.WriteHeader(h); err != nil {
			out.Close()
			return err
		}
		if _, err := io.Copy(tw, tr); err != nil {
			out.Close()
			return err
		}
	}
	if err := tw.Close(); err != nil {
		out.Close()
		return err
	}
	if err := zw.Close(); err != nil {
		out.Close()
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	// Windows cannot replace a file that is still open.
	if err := in.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, file)
}

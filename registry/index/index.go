// Package index implements Dovetail's signed static index (registry/schema/index.schema.json).
package index

import (
	"crypto/ed25519"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/Masterminds/semver/v3"

	"github.com/yiyiSmallti/precinct-dovetail/registry/pkgfile"
	"github.com/yiyiSmallti/precinct-dovetail/registry/signing"
)

// SchemaVersion is the index major version; hosts reject unknown major versions.
// Version 2 adds versions[].description. Version 1 verifiers rebuilt the signed
// payload from the fields they knew, so a field they did not know broke the
// signature; the bump makes them reject the index plainly instead.
const SchemaVersion = 2

// FileName is the index file name inside a published directory.
const FileName = "index.json"

type Index struct {
	SchemaVersion int      `json:"schemaVersion"`
	Plugins       []Plugin `json:"plugins"`
	SignedAt      string   `json:"signedAt"`
	KeyID         string   `json:"keyId"`
	Signature     string   `json:"signature"`

	// rawPlugins is plugins as read, so that verifying covers fields this
	// version does not know; nil once the index is changed here.
	rawPlugins json.RawMessage
}

// UnmarshalJSON keeps the plugins array as read alongside the decoded one.
func (ix *Index) UnmarshalJSON(b []byte) error {
	type plain Index
	if err := json.Unmarshal(b, (*plain)(ix)); err != nil {
		return err
	}
	var raw struct {
		Plugins json.RawMessage `json:"plugins"`
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		return err
	}
	ix.rawPlugins = raw.Plugins
	return nil
}

// MarshalJSON writes plugins as read while the index is unchanged, so that
// saving a verified index (a mirror that does not re-sign) keeps the fields
// this version does not know and with them the signature. Changes go
// through Add or Sign, which drop the raw form.
func (ix Index) MarshalJSON() ([]byte, error) {
	type plain Index
	if ix.rawPlugins == nil {
		return json.Marshal(plain(ix))
	}
	// The fields in Index's order: a mirror's index.json stays byte-identical.
	return json.Marshal(struct {
		SchemaVersion int             `json:"schemaVersion"`
		Plugins       json.RawMessage `json:"plugins"`
		SignedAt      string          `json:"signedAt"`
		KeyID         string          `json:"keyId"`
		Signature     string          `json:"signature"`
	}{ix.SchemaVersion, ix.rawPlugins, ix.SignedAt, ix.KeyID, ix.Signature})
}

type Plugin struct {
	Name     string    `json:"name"`
	Versions []Version `json:"versions"`
}

type Version struct {
	Version      string            `json:"version"`
	SHA256       string            `json:"sha256"`
	Size         int64             `json:"size"`
	URL          string            `json:"url"`
	SigURL       string            `json:"sigUrl"`
	PublishedAt  string            `json:"publishedAt"`
	Description  string            `json:"description,omitempty"`
	Engines      map[string]string `json:"engines,omitempty"`
	Dependencies map[string]string `json:"dependencies,omitempty"`
	Alcove       *HostDecl         `json:"alcove,omitempty"`
	Gatehouse    *HostDecl         `json:"gatehouse,omitempty"`
}

// HostDecl is what a host needs from the package's host field before downloading it.
type HostDecl struct {
	Host         string   `json:"host"`
	Requires     []string `json:"requires,omitempty"`
	Profiles     []string `json:"profiles,omitempty"`
	Capabilities []string `json:"capabilities,omitempty"`
}

// unsigned is the index minus its signature fields: the bytes the signature covers.
func (ix *Index) unsigned() any {
	var plugins any = ix.Plugins
	if ix.rawPlugins != nil {
		plugins = ix.rawPlugins
	}
	return struct {
		SchemaVersion int    `json:"schemaVersion"`
		Plugins       any    `json:"plugins"`
		SignedAt      string `json:"signedAt"`
	}{ix.SchemaVersion, plugins, ix.SignedAt}
}

// Sign sorts the index, stamps signedAt and signs it.
func (ix *Index) Sign(priv ed25519.PrivateKey, now time.Time) error {
	ix.SchemaVersion, ix.rawPlugins = SchemaVersion, nil
	if ix.Plugins == nil {
		ix.Plugins = []Plugin{}
	}
	sort.Slice(ix.Plugins, func(i, j int) bool { return ix.Plugins[i].Name < ix.Plugins[j].Name })
	ix.SignedAt = now.UTC().Format(time.RFC3339)
	var err error
	ix.KeyID, ix.Signature, err = signing.SignIndex(priv, ix.unsigned())
	return err
}

// SchemaTooNewError reports an index whose schemaVersion is newer than this
// build knows how to verify: the index was written by a newer Dovetail (or a
// newer publisher) than the one reading it, so the reader is out of date.
type SchemaTooNewError struct {
	Got int // schemaVersion of the index
	Max int // highest schemaVersion this build understands
}

func (e *SchemaTooNewError) Error() string {
	return fmt.Sprintf("unsupported index schemaVersion %d (this build supports up to %d)", e.Got, e.Max)
}

// Verify checks the index signature against trusted keys.
func (ix *Index) Verify(keys []signing.PublicKey) (string, error) {
	if ix.SchemaVersion < 1 {
		return "", fmt.Errorf("unsupported index schemaVersion %d", ix.SchemaVersion)
	}
	if ix.SchemaVersion > SchemaVersion {
		return "", &SchemaTooNewError{Got: ix.SchemaVersion, Max: SchemaVersion}
	}
	return signing.VerifyIndex(ix.unsigned(), ix.KeyID, ix.Signature, keys)
}

// Add records a package version; republishing an existing version is allowed only with identical bytes.
// A new version must be newer than every version already published for the name, so a release never
// reports a lower number than one already out: otherwise a host that has the newer version keeps it and
// stops offering the upgrade, and the market cannot hand the newer sidecar back through an update.
func (ix *Index) Add(m *pkgfile.Manifest, v Version) error {
	ix.rawPlugins = nil
	v.Engines, v.Dependencies, v.Description = m.Engines, m.Dependencies, m.Description
	if a := m.Alcove; a != nil {
		v.Alcove = &HostDecl{Host: a.Host, Requires: a.Requires, Profiles: a.Profiles, Capabilities: a.Capabilities}
	}
	if g := m.Gatehouse; g != nil {
		v.Gatehouse = &HostDecl{Host: g.Host, Capabilities: g.Extensions}
	}
	// Different names can flatten to the same file name (@acme/tool vs acme-tool); never let one overwrite another.
	for _, p := range ix.Plugins {
		for _, old := range p.Versions {
			if p.Name != m.Name && (old.URL == v.URL || old.SigURL == v.SigURL) {
				return fmt.Errorf("%s@%s would be stored at %s, which %s@%s already uses", m.Name, v.Version, v.URL, p.Name, old.Version)
			}
		}
	}
	for i := range ix.Plugins {
		p := &ix.Plugins[i]
		if p.Name != m.Name {
			continue
		}
		for j, old := range p.Versions {
			if old.Version == v.Version {
				if old.SHA256 != v.SHA256 {
					return fmt.Errorf("%s@%s is already published with different contents; bump the version", m.Name, v.Version)
				}
				v.PublishedAt = old.PublishedAt
				p.Versions[j] = v
				return nil
			}
		}
		if err := ensureNewer(m.Name, v.Version, p.Versions); err != nil {
			return err
		}
		p.Versions = append(p.Versions, v)
		return nil
	}
	ix.Plugins = append(ix.Plugins, Plugin{Name: m.Name, Versions: []Version{v}})
	return nil
}

// ensureNewer refuses to add a version that is not strictly above every
// version already published for name. Existing entries that are not SemVer are
// skipped rather than treated as a floor: they predate the rule and must not
// block a legitimate bump.
func ensureNewer(name, version string, versions []Version) error {
	v, err := semver.NewVersion(version)
	if err != nil {
		return fmt.Errorf("%s: version %q is not SemVer", name, version)
	}
	var maxV *semver.Version
	var maxRaw string
	for _, old := range versions {
		ov, err := semver.NewVersion(old.Version)
		if err != nil {
			continue
		}
		if maxV == nil || ov.GreaterThan(maxV) {
			maxV, maxRaw = ov, old.Version
		}
	}
	if maxV != nil && !v.GreaterThan(maxV) {
		return fmt.Errorf("%s@%s is not newer than the published %s@%s; bump the version above it", name, version, name, maxRaw)
	}
	return nil
}

// Find returns a plugin version.
func (ix *Index) Find(name, version string) (*Version, bool) {
	for _, p := range ix.Plugins {
		if p.Name == name {
			for i := range p.Versions {
				if p.Versions[i].Version == version {
					return &p.Versions[i], true
				}
			}
		}
	}
	return nil, false
}

// Source is where an index lives: a local directory or an http(s) URL of index.json or its directory.
type Source struct {
	base *url.URL // directory, with trailing slash
	dir  string   // set for local sources
}

// Open parses a location.
func Open(loc string) (*Source, error) {
	if strings.HasPrefix(loc, "http://") || strings.HasPrefix(loc, "https://") {
		u, err := url.Parse(loc)
		if err != nil {
			return nil, err
		}
		if strings.HasSuffix(u.Path, "/"+FileName) {
			u.Path = strings.TrimSuffix(u.Path, FileName)
		} else if !strings.HasSuffix(u.Path, "/") {
			u.Path += "/"
		}
		return &Source{base: u}, nil
	}
	if filepath.Base(loc) == FileName {
		loc = filepath.Dir(loc)
	}
	abs, err := filepath.Abs(loc)
	if err != nil {
		return nil, err
	}
	return &Source{dir: abs}, nil
}

// Fetch opens a path or URL relative to the index directory.
func (s *Source) Fetch(ref string) (io.ReadCloser, error) {
	if s.dir != "" {
		if strings.Contains(ref, "://") {
			return nil, fmt.Errorf("local index refers to remote file %s", ref)
		}
		p := filepath.Join(s.dir, filepath.FromSlash(ref))
		if !strings.HasPrefix(p, s.dir+string(filepath.Separator)) && p != s.dir {
			return nil, fmt.Errorf("path %s escapes the index directory", ref)
		}
		return os.Open(p)
	}
	u, err := s.base.Parse(ref)
	if err != nil {
		return nil, err
	}
	resp, err := http.Get(u.String())
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, fmt.Errorf("GET %s: %s", u, resp.Status)
	}
	return resp.Body, nil
}

// Load reads the index document; it does not verify it.
func (s *Source) Load() (*Index, error) {
	r, err := s.Fetch(FileName)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	var ix Index
	if err := json.NewDecoder(io.LimitReader(r, 64<<20)).Decode(&ix); err != nil {
		return nil, fmt.Errorf("index.json: %w", err)
	}
	return &ix, nil
}

// LoadDir reads index.json from a local directory, or returns an empty index when there is none yet.
func LoadDir(dir string) (*Index, error) {
	b, err := os.ReadFile(filepath.Join(dir, FileName))
	if os.IsNotExist(err) {
		return &Index{SchemaVersion: SchemaVersion, Plugins: []Plugin{}}, nil
	}
	if err != nil {
		return nil, err
	}
	var ix Index
	if err := json.Unmarshal(b, &ix); err != nil {
		return nil, fmt.Errorf("index.json: %w", err)
	}
	return &ix, nil
}

// Save writes index.json atomically.
func (ix *Index) Save(dir string) error {
	b, err := json.MarshalIndent(ix, "", "  ")
	if err != nil {
		return err
	}
	tmp := filepath.Join(dir, FileName+".tmp")
	if err := os.WriteFile(tmp, append(b, '\n'), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(dir, FileName))
}

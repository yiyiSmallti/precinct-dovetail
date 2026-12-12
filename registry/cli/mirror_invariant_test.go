package main

// 不变量 RG-8（mirror 往返）：对一份能通过 verify 的源仓库，mirror 返回 nil 时，
// 目标目录用同一组受信公钥（如用 -key 重签，则再加该公钥）跑 verify 也必须通过，
// 且每个 name@version 的 sha256 与源一致。

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	mrand "math/rand"
	"os"
	"path/filepath"
	"sort"
	"testing"
	"time"

	"github.com/yiyiSmallti/precinct-dovetail/registry/index"
	"github.com/yiyiSmallti/precinct-dovetail/registry/pkgfile"
	"github.com/yiyiSmallti/precinct-dovetail/registry/signing"
)

func invTgz(t *testing.T, name, version, salt string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	files := [][2]string{
		{"package/package.json", `{"name":"` + name + `","version":"` + version + `","engines":{"dsh":"*"},"dsh":{"bundle":{"patch":"./p.yml"}}}`},
		{"package/p.yml", "[] # " + salt + "\n"},
	}
	for _, f := range files {
		if err := tw.WriteHeader(&tar.Header{Name: f[0], Mode: 0o644, Size: int64(len(f[1]))}); err != nil {
			t.Fatal(err)
		}
		tw.Write([]byte(f[1]))
	}
	tw.Close()
	gz.Close()
	return buf.Bytes()
}

type invKey struct {
	pub, key string
	pk       ed25519.PublicKey
	sk       ed25519.PrivateKey
}

func newInvKey(t *testing.T) invKey {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	d := t.TempDir()
	k := invKey{pub: filepath.Join(d, "k.pub"), key: filepath.Join(d, "k.key"), pk: pub, sk: priv}
	os.WriteFile(k.pub, []byte(signing.EncodePublic(pub)+"\n"), 0o644)
	os.WriteFile(k.key, []byte(base64.StdEncoding.EncodeToString(priv.Seed())+"\n"), 0o600)
	return k
}

func shas(t *testing.T, dir string) map[string]string {
	ix, err := index.LoadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, p := range ix.Plugins {
		for _, v := range p.Versions {
			out[p.Name+"@"+v.Version] = v.SHA256
		}
	}
	return out
}

func TestInvariantMirrorRoundTrip(t *testing.T) {
	rng := mrand.New(mrand.NewSource(5))
	names := []string{"@acme/tool", "acme-tool2", "@p/daily", "zed"}
	// Ascending SemVer per name: Add refuses a version at or below the newest
	// already published, so a fixture index has to be published the way a
	// real release is, lowest first.
	vers := []string{"0.1.0", "1.0.0-rc.1", "1.0.0", "2.3.4+b7"}
	rank := map[string]int{}
	for i, v := range vers {
		rank[v] = i
	}
	for round := 0; round < 12; round++ {
		k := newInvKey(t)
		src, work := t.TempDir(), t.TempDir()
		type pkgAt struct{ name, version, path string }
		var pkgs []pkgAt
		for i := 0; i < 1+rng.Intn(5); i++ {
			n, v := names[rng.Intn(len(names))], vers[rng.Intn(len(vers))]
			f := filepath.Join(work, fmt.Sprintf("%d.tgz", i))
			os.WriteFile(f, invTgz(t, n, v, n+v), 0o644) // same name@version gives same bytes
			pkgs = append(pkgs, pkgAt{n, v, f})
		}
		sort.SliceStable(pkgs, func(i, j int) bool {
			if pkgs[i].name != pkgs[j].name {
				return pkgs[i].name < pkgs[j].name
			}
			return rank[pkgs[i].version] < rank[pkgs[j].version]
		})
		files := make([]string, len(pkgs))
		for i := range pkgs {
			files[i] = pkgs[i].path
		}
		if err := publish(append(files, "-dir", src, "-key", k.key)); err != nil {
			t.Fatal(err)
		}
		if err := verify([]string{src, "-pub", k.pub}); err != nil {
			t.Fatalf("published repo does not verify: %v", err)
		}
		// Canonical layout: mirror needs no key and the copy keeps the original signature.
		dst := t.TempDir()
		if err := mirror([]string{src, dst, "-pub", k.pub}); err != nil {
			t.Fatal(err)
		}
		if err := verify([]string{dst, "-pub", k.pub}); err != nil {
			t.Fatalf("round %d: mirror output does not verify: %v", round, err)
		}
		if fmt.Sprint(shas(t, src)) != fmt.Sprint(shas(t, dst)) {
			t.Fatalf("mirror changed contents")
		}
		// Mirror of the mirror is again verifiable.
		dst2 := t.TempDir()
		if err := mirror([]string{dst, dst2, "-pub", k.pub}); err != nil {
			t.Fatal(err)
		}
		if err := verify([]string{dst2, "-pub", k.pub}); err != nil {
			t.Fatal(err)
		}
	}
}

// Non-canonical URLs: mirror re-signs with -key; the consumer trusting both keys verifies.
func TestInvariantMirrorRewrittenVerifies(t *testing.T) {
	src, mk := newInvKey(t), newInvKey(t)
	dir := t.TempDir()
	ix := &index.Index{}
	for i, nv := range [][2]string{{"@acme/a", "1.0.0"}, {"@acme/a", "1.1.0"}, {"b", "0.0.1"}} {
		body := invTgz(t, nv[0], nv[1], "x")
		rel := fmt.Sprintf("store/%d/blob.tgz", i)
		os.MkdirAll(filepath.Join(dir, filepath.Dir(rel)), 0o755)
		os.WriteFile(filepath.Join(dir, rel), body, 0o644)
		sha, size, _ := signing.Digest(bytes.NewReader(body))
		os.WriteFile(filepath.Join(dir, rel+".sig"), signing.SignPackage(src.sk, sha).Encode(), 0o644)
		if err := ix.Add(&pkgfile.Manifest{Name: nv[0], Version: nv[1]}, index.Version{Version: nv[1], SHA256: sha, Size: size, URL: rel, SigURL: rel + ".sig", PublishedAt: "2026-12-01T00:00:00Z"}); err != nil {
			t.Fatal(err)
		}
	}
	ix.Sign(src.sk, time.Now())
	ix.Save(dir)
	dst := t.TempDir()
	if err := mirror([]string{dir, dst, "-pub", src.pub}); err == nil {
		t.Fatal("non-canonical mirror without -key must fail")
	}
	dst = t.TempDir()
	if err := mirror([]string{dir, dst, "-pub", src.pub, "-key", mk.key}); err != nil {
		t.Fatal(err)
	}
	if err := verify([]string{dst, "-pub", src.pub, "-pub", mk.pub}); err != nil {
		t.Fatalf("re-signed mirror does not verify: %v", err)
	}
	if err := verify([]string{dst, "-pub", src.pub}); err == nil {
		t.Fatal("re-signed index verified without the mirror key")
	}
}

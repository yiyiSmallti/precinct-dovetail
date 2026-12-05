package index

// 不变量 RG-4..RG-7（签名索引，index.go）：
//  RG-4 签名-保存-读取-验证往返：Sign → Save → LoadDir/Load → Verify 成立，
//       且读回的 Plugins/SignedAt/SchemaVersion 与签名时一致。
//  RG-5 语义绑定（签名不可绕过）：对签好的 index.json 做任意字节级篡改，只要
//       仍能解析且 Verify 通过，解码出的 (SchemaVersion, Plugins, SignedAt)
//       必须与原来完全相同（只允许空白、转义写法、键顺序这类无语义改动）。
//       随机变异 + 结构化变异（大小写变体键、重复键、未知字段）。
//  RG-6 schemaVersion 不在 [1, SchemaVersion] 的索引即使签名正确也被拒绝。
//  RG-7 生成方/消费方一致：FileName 冲突（不同包名展平成同一文件名）必被 Add 拒绝；
//       同名包的不同版本文件名互不相同。

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"fmt"
	mrand "math/rand"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/yiyiSmallti/precinct-dovetail/registry/pkgfile"
	"github.com/yiyiSmallti/precinct-dovetail/registry/signing"
)

func sampleIndex(t testing.TB) (*Index, []signing.PublicKey, ed25519.PrivateKey) {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	ix := &Index{}
	for i, name := range []string{"@precinct/daily", "@precinct/cloister", "tool"} {
		for _, ver := range []string{"0.1.0", "0.2.0-rc.1"} {
			m := &pkgfile.Manifest{Name: name, Version: ver, Description: "说明 <b>&",
				Engines: map[string]string{"dsh": ">=0.3.0"}, Alcove: &pkgfile.Alcove{Protocol: 1, Host: "^0.4.0", Capabilities: []string{"inbox"}}}
			file := pkgfile.FileName(name, ver)
			v := Version{Version: ver, SHA256: fmt.Sprintf("%064x", i*7+len(ver)), Size: int64(100 + i), URL: "packages/" + file,
				SigURL: "packages/" + file + ".sig", PublishedAt: "2026-12-01T00:00:00Z"}
			if err := ix.Add(m, v); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := ix.Sign(priv, time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	return ix, []signing.PublicKey{{ID: signing.KeyID(pub), Key: pub}}, priv
}

func semantic(ix *Index) string {
	b, _ := json.Marshal(struct {
		S int
		P []Plugin
		A string
	}{ix.SchemaVersion, ix.Plugins, ix.SignedAt})
	return string(b)
}

func TestInvariantIndexRoundTrip(t *testing.T) {
	ix, keys, _ := sampleIndex(t)
	dir := t.TempDir()
	if err := ix.Save(dir); err != nil {
		t.Fatal(err)
	}
	for _, load := range []func() (*Index, error){
		func() (*Index, error) { return LoadDir(dir) },
		func() (*Index, error) { s, _ := Open(filepath.Join(dir, FileName)); return s.Load() },
	} {
		got, err := load()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := got.Verify(keys); err != nil {
			t.Fatalf("round trip does not verify: %v", err)
		}
		if semantic(got) != semantic(ix) {
			t.Fatalf("round trip changed the index:\n%s\n%s", semantic(got), semantic(ix))
		}
		// Saving the verified index again (a mirror without re-signing) still verifies.
		d2 := t.TempDir()
		if err := got.Save(d2); err != nil {
			t.Fatal(err)
		}
		again, _ := LoadDir(d2)
		if _, err := again.Verify(keys); err != nil || semantic(again) != semantic(ix) {
			t.Fatalf("re-saved index: %v", err)
		}
	}
}

// checkTampered reports a semantic change that still verifies.
func checkTampered(t testing.TB, orig string, keys []signing.PublicKey, b []byte) {
	var got Index
	if json.Unmarshal(b, &got) != nil {
		return
	}
	if _, err := got.Verify(keys); err != nil {
		return
	}
	if s := semantic(&got); s != orig {
		t.Fatalf("签名仍通过但内容变了：\n变异后：%s\n原始：%s\n输入：%s", s, orig, b)
	}
}

func signedBytes(t testing.TB) ([]byte, string, []signing.PublicKey) {
	ix, keys, _ := sampleIndex(t)
	dir := t.TempDir()
	if err := ix.Save(dir); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(dir, FileName))
	return b, semantic(ix), keys
}

func TestInvariantIndexTamperRandom(t *testing.T) {
	b, orig, keys := signedBytes(t)
	rng := mrand.New(mrand.NewSource(11))
	alphabet := []byte(` "{}[],:0123456789abcdefABCDEF\u.-+eE` + "\n")
	for i := 0; i < 30000; i++ {
		m := append([]byte(nil), b...)
		for k := 0; k <= rng.Intn(3); k++ {
			p := rng.Intn(len(m))
			switch rng.Intn(3) {
			case 0:
				m[p] = alphabet[rng.Intn(len(alphabet))]
			case 1:
				m = append(m[:p], m[p+1:]...)
			default:
				m = append(m[:p], append([]byte{alphabet[rng.Intn(len(alphabet))]}, m[p:]...)...)
			}
		}
		checkTampered(t, orig, keys, m)
	}
}

func TestInvariantIndexTamperStructured(t *testing.T) {
	b, orig, keys := signedBytes(t)
	s := string(b)
	first := strings.Index(s, `"sha256": "`)
	edits := []string{
		// a case variant of a known key, before and after the real one
		strings.Replace(s, `"sha256": "`, `"SHA256": "ff", "sha256": "`, 1),
		strings.Replace(s, `"sha256": "`, `"Sha256": "ff", "sha256": "`, 1)[:first] + s[first:],
		strings.Replace(s, `"sha256": "`, `"ſha256": "ff", "sha256": "`, 1), // long s folds to s in encoding/json
		// an exact duplicate before the real one (last one wins in both decoders)
		strings.Replace(s, `"sha256": "`, `"sha256": "00", "sha256": "`, 1),
		// an exact duplicate after the real one
		strings.Replace(s, `"size": `, `"sha256": "00", "size": `, 1),
		// top-level case variants and duplicates of the signed fields
		strings.Replace(s, `"signedAt"`, `"plugins": [], "signedAt"`, 1),
		strings.Replace(s, `"signedAt"`, `"PLUGINS": [], "signedAt"`, 1),
		strings.Replace(s, `"keyId"`, `"SchemaVersion": 1, "keyId"`, 1),
		strings.Replace(s, `"keyId"`, `"SIGNEDAT": "2030-01-01T00:00:00Z", "keyId"`, 1),
		// unknown fields outside what is signed are ignored, which is fine
		strings.Replace(s, `"keyId"`, `"extra": 1, "keyId"`, 1),
		// escapes and whitespace only
		strings.ReplaceAll(s, `"name"`, `"name"`),
		strings.ReplaceAll(s, "\n", " \r\n\t"),
	}
	for _, e := range edits {
		checkTampered(t, orig, keys, []byte(e))
	}
}

func FuzzInvariantIndexTamper(f *testing.F) {
	b, orig, keys := signedBytes(f)
	f.Add(b)
	f.Fuzz(func(t *testing.T, m []byte) { checkTampered(t, orig, keys, m) })
}

func TestInvariantSchemaVersionGate(t *testing.T) {
	_, keys, priv := sampleIndex(t)
	for _, sv := range []int{0, -1, SchemaVersion + 1, 99} {
		ix := &Index{SchemaVersion: sv, Plugins: []Plugin{}, SignedAt: "2026-12-05T00:00:00Z"}
		// Sign by hand with the version kept.
		var err error
		ix.KeyID, ix.Signature, err = signing.SignIndex(priv, ix.unsigned())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := ix.Verify(keys); err == nil {
			t.Fatalf("schemaVersion %d accepted", sv)
		}
	}
}

func TestInvariantFileNameCollisionsRejected(t *testing.T) {
	// Every npm-valid name over a small alphabet, scoped and not.
	var names []string
	var gen func(prefix string, n int)
	gen = func(prefix string, n int) {
		if n == 0 {
			return
		}
		for _, c := range []string{"a", "b", "-", "1"} {
			s := prefix + c
			if s[0] != '-' {
				names = append(names, s)
				gen(s, n-1)
			}
		}
	}
	gen("", 3)
	var all []string
	for _, n := range names {
		all = append(all, n)
		for _, sc := range []string{"a", "a-b", "b"} {
			all = append(all, "@"+sc+"/"+n)
		}
	}
	versions := []string{"1.0.0", "1.0.0-a", "0.1.0-b.1"}
	byFile := map[string][2]string{}
	collisions := 0
	for _, n := range all {
		for _, v := range versions {
			f := pkgfile.FileName(n, v)
			if prev, ok := byFile[f]; ok {
				if prev[0] == n {
					t.Fatalf("same name, two versions share %s: %s and %s", f, prev[1], v)
				}
				collisions++
				ix := &Index{}
				mk := func(name, ver string) (*pkgfile.Manifest, Version) {
					return &pkgfile.Manifest{Name: name, Version: ver}, Version{Version: ver, SHA256: strings.Repeat("a", 64), URL: "packages/" + pkgfile.FileName(name, ver), SigURL: "packages/" + pkgfile.FileName(name, ver) + ".sig"}
				}
				m1, v1 := mk(prev[0], prev[1])
				m2, v2 := mk(n, v)
				if err := ix.Add(m1, v1); err != nil {
					t.Fatal(err)
				}
				if err := ix.Add(m2, v2); err == nil {
					t.Fatalf("%s@%s and %s@%s both stored at %s", prev[0], prev[1], n, v, f)
				}
				continue
			}
			byFile[f] = [2]string{n, v}
		}
	}
	if collisions == 0 {
		t.Fatal("the domain has no collision to check")
	}
	_ = bytes.Equal
	_ = reflect.DeepEqual
}

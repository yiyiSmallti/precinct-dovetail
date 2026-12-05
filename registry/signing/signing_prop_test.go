package signing

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

// Property tests generalising fixed bugs; see docs/property-tests.md.

// [B09] A .tgz.sig is what Alcove reads: one line of standard base64 of the
// 64-byte Ed25519 signature over the raw 32-byte sha256 digest. Any reader
// with only the public key and the digest verifies it; another file's
// digest or another key does not.
func TestProp_PackageSignatureFormat(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		seed := rapid.SliceOfN(rapid.Byte(), 32, 32).Draw(t, "seed")
		priv := ed25519.NewKeyFromSeed(seed)
		pub := priv.Public().(ed25519.PublicKey)
		body := rapid.SliceOf(rapid.Byte()).Draw(t, "file")
		sum := sha256.Sum256(body)
		sha := hex.EncodeToString(sum[:])

		enc := SignPackage(priv, sha).Encode()
		lines := strings.Split(strings.TrimSuffix(string(enc), "\n"), "\n")
		if len(lines) != 1 {
			t.Fatalf(".sig is %d lines", len(lines))
		}
		raw, err := base64.StdEncoding.DecodeString(lines[0])
		if err != nil || len(raw) != ed25519.SignatureSize {
			t.Fatalf(".sig is not base64 of 64 bytes: %q", enc)
		}
		// Independent check, as Alcove's internal/plugins/sig does it.
		if !ed25519.Verify(pub, sum[:], raw) {
			t.Fatalf("signature is not over the raw digest")
		}
		// Public keys are plain base64 of 32 bytes.
		if k, err := base64.StdEncoding.DecodeString(EncodePublic(pub)); err != nil || len(k) != 32 {
			t.Fatalf("public key encoding %q", EncodePublic(pub))
		}
		parsed, err := ParsePackageSignature(enc)
		if err != nil {
			t.Fatal(err)
		}
		pk, _ := ParsePublic(EncodePublic(pub))
		if _, err := VerifyPackage(parsed, sha, []PublicKey{pk}); err != nil {
			t.Fatalf("own signature rejected: %v", err)
		}
		other := sha256.Sum256(append(body, rapid.Byte().Draw(t, "extra")))
		if _, err := VerifyPackage(parsed, hex.EncodeToString(other[:]), []PublicKey{pk}); err == nil {
			t.Fatalf("signature verifies for another file")
		}
	})
}

// [B10] keygen never reuses an existing secret file: whatever is at
// <prefix>.key (content and mode) is left untouched and Generate fails.
func TestProp_GenerateKeyIsExclusive(t *testing.T) {
	dir := t.TempDir()
	n := 0
	rapid.Check(t, func(t *rapid.T) {
		n++
		prefix := filepath.Join(dir, "k"+strings.Repeat("x", n%7)+string(rune('a'+n%26))+hex.EncodeToString([]byte{byte(n), byte(n >> 8)}))
		exists := rapid.Bool().Draw(t, "exists")
		content := rapid.SliceOf(rapid.Byte()).Draw(t, "content")
		mode := os.FileMode(rapid.SampledFrom([]int{0o600, 0o644, 0o640, 0o666}).Draw(t, "mode"))
		if exists {
			if err := os.WriteFile(prefix+".key", content, mode); err != nil {
				t.Fatal(err)
			}
			os.Chmod(prefix+".key", mode)
		}
		_, err := Generate(prefix)
		if !exists {
			if err != nil {
				t.Fatalf("fresh prefix: %v", err)
			}
			st, _ := os.Stat(prefix + ".key")
			if st.Mode().Perm() != 0o600 {
				t.Fatalf("new key mode %o", st.Mode().Perm())
			}
			return
		}
		if err == nil {
			t.Fatalf("Generate overwrote an existing key file")
		}
		got, _ := os.ReadFile(prefix + ".key")
		st, _ := os.Stat(prefix + ".key")
		if string(got) != string(content) || st.Mode().Perm() != mode {
			t.Fatalf("existing key file changed: mode %o -> %o", mode, st.Mode().Perm())
		}
	})
}

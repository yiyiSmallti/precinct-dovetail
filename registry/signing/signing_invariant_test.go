package signing

// 不变量 RG-1..RG-3（签名格式，signing.go）：
//  RG-1 包签名往返：SignPackage→Encode→ParsePackageSignature→VerifyPackage
//       对签名者的公钥成立；对摘要或签名任一比特翻转都失败；对其他受信公钥失败。
//  RG-2 公钥编码往返：ParsePublic(EncodePublic(k)) == k，容忍 "ed25519:" 前缀
//       与首尾空白；KeyID 只取决于公钥字节。
//  RG-3 Canonical 幂等且与键顺序、空白、字符串转义写法无关：
//       Canonical(decode(Canonical(x))) == Canonical(x)。

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math/big"
	"testing"
	"testing/quick"
)

func TestInvariantPackageSignatureRoundTrip(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	pub2, _, _ := ed25519.GenerateKey(rand.Reader)
	k := PublicKey{ID: KeyID(pub), Key: pub}
	k2 := PublicKey{ID: KeyID(pub2), Key: pub2}
	f := func(content []byte, flip uint16) bool {
		sum := sha256.Sum256(content)
		sha := hex.EncodeToString(sum[:])
		sig := SignPackage(priv, sha)
		parsed, err := ParsePackageSignature(append([]byte("  \n"), sig.Encode()...))
		if err != nil {
			return false
		}
		if id, err := VerifyPackage(parsed, sha, []PublicKey{k2, k}); err != nil || id != k.ID {
			return false
		}
		if _, err := VerifyPackage(parsed, sha, []PublicKey{k2}); err == nil {
			return false
		}
		bad := append([]byte(nil), parsed.Signature...)
		bad[int(flip)%len(bad)] ^= 1 << (flip % 8)
		if _, err := VerifyPackage(PackageSignature{bad}, sha, []PublicKey{k}); err == nil {
			return false
		}
		d := append([]byte(nil), sum[:]...)
		d[int(flip)%len(d)] ^= 1 << (flip % 8)
		_, err = VerifyPackage(parsed, hex.EncodeToString(d), []PublicKey{k})
		return err != nil
	}
	if err := quick.Check(f, &quick.Config{MaxCount: 300}); err != nil {
		t.Fatal(err)
	}
}

func TestInvariantPublicKeyRoundTrip(t *testing.T) {
	for i := 0; i < 200; i++ {
		pub, _, _ := ed25519.GenerateKey(rand.Reader)
		for _, s := range []string{EncodePublic(pub), "ed25519:" + EncodePublic(pub), " \n" + EncodePublic(pub) + "\n"} {
			k, err := ParsePublic(s)
			if err != nil || !bytes.Equal(k.Key, pub) || k.ID != KeyID(pub) {
				t.Fatalf("ParsePublic(%q) = %v, %v", s, k, err)
			}
		}
	}
}

func randJSON(depth int) any {
	n, _ := rand.Int(rand.Reader, big.NewInt(6))
	switch {
	case depth > 3 || n.Int64() == 0:
		b := make([]byte, 6)
		rand.Read(b)
		return string(b) + "<&> é"
	case n.Int64() == 1:
		m, _ := rand.Int(rand.Reader, big.NewInt(1<<40))
		return m.Int64() - (1 << 39)
	case n.Int64() == 2:
		return n.Int64()%2 == 0
	case n.Int64() == 3:
		var a []any
		for i := 0; i < 3; i++ {
			a = append(a, randJSON(depth+1))
		}
		return a
	default:
		m := map[string]any{}
		for i := 0; i < 3; i++ {
			k := make([]byte, 3)
			rand.Read(k)
			m[hex.EncodeToString(k)] = randJSON(depth + 1)
		}
		return m
	}
}

func TestInvariantCanonicalIdempotent(t *testing.T) {
	for i := 0; i < 500; i++ {
		v := randJSON(0)
		c1, err := Canonical(v)
		if err != nil {
			t.Fatal(err)
		}
		// Re-encode with indentation and escaped characters: the canonical form does not change.
		var generic any
		json.Unmarshal(c1, &generic)
		pretty, _ := json.MarshalIndent(generic, "", "   ")
		var again any
		d := json.NewDecoder(bytes.NewReader(pretty))
		d.UseNumber()
		d.Decode(&again)
		c2, err := Canonical(again)
		if err != nil || !bytes.Equal(c1, c2) {
			t.Fatalf("canonical not stable:\n%s\n%s", c1, c2)
		}
	}
}

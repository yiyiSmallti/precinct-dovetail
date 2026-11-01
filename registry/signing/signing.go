// Package signing implements Dovetail's Ed25519 key, package-signature and index-signature formats (Dovetail SPEC 2).
package signing

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
)

const (
	// Index signatures carry a prefix, so they can never be confused with package signatures (which sign a bare 32-byte digest).
	indexDomain = "dovetail-index-v1\n"
	pubPrefix   = "ed25519:"
)

// PublicKey is a trusted Ed25519 key with its derived id.
type PublicKey struct {
	ID  string
	Key ed25519.PublicKey
}

// KeyID is the first 8 bytes of sha256(public key), hex.
func KeyID(pub ed25519.PublicKey) string {
	sum := sha256.Sum256(pub)
	return hex.EncodeToString(sum[:8])
}

// EncodePublic renders a public key as standard base64 of its 32 bytes (the format Alcove reads).
func EncodePublic(pub ed25519.PublicKey) string {
	return base64.StdEncoding.EncodeToString(pub)
}

// ParsePublic parses standard base64 of 32 bytes; a leading "ed25519:" is tolerated.
func ParsePublic(s string) (PublicKey, error) {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(strings.TrimSpace(s), pubPrefix))
	if err != nil || len(raw) != ed25519.PublicKeySize {
		return PublicKey{}, errors.New("malformed ed25519 public key")
	}
	return PublicKey{ID: KeyID(raw), Key: raw}, nil
}

// LoadPublicKeys reads one key per file.
func LoadPublicKeys(paths []string) ([]PublicKey, error) {
	var keys []PublicKey
	for _, p := range paths {
		b, err := os.ReadFile(p)
		if err != nil {
			return nil, err
		}
		k, err := ParsePublic(string(b))
		if err != nil {
			return nil, fmt.Errorf("%s: %w", p, err)
		}
		keys = append(keys, k)
	}
	return keys, nil
}

// Generate writes <prefix>.key (base64 seed, mode 0600) and <prefix>.pub.
func Generate(prefix string) (PublicKey, error) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return PublicKey{}, err
	}
	// Create the secret exclusively so an existing file (and its permissions) is never reused.
	f, err := os.OpenFile(prefix+".key", os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return PublicKey{}, fmt.Errorf("refusing to write key: %w", err)
	}
	if _, err := f.WriteString(base64.StdEncoding.EncodeToString(priv.Seed()) + "\n"); err != nil {
		f.Close()
		return PublicKey{}, err
	}
	if err := f.Close(); err != nil {
		return PublicKey{}, err
	}
	if err := os.WriteFile(prefix+".pub", []byte(EncodePublic(pub)+"\n"), 0o644); err != nil {
		return PublicKey{}, err
	}
	return PublicKey{ID: KeyID(pub), Key: pub}, nil
}

// LoadPrivate reads a key written by Generate.
func LoadPrivate(path string) (ed25519.PrivateKey, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	seed, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(b)))
	if err != nil || len(seed) != ed25519.SeedSize {
		return nil, fmt.Errorf("%s: malformed ed25519 private key", path)
	}
	return ed25519.NewKeyFromSeed(seed), nil
}

// Digest returns the hex sha256 and size of r.
func Digest(r io.Reader) (string, int64, error) {
	h := sha256.New()
	n, err := io.Copy(h, r)
	return hex.EncodeToString(h.Sum(nil)), n, err
}

// DigestFile hashes a file.
func DigestFile(path string) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	return Digest(f)
}

// PackageSignature is a detached package signature. On disk (<file>.tgz.sig) it is one line of standard base64 of
// the 64-byte Ed25519 signature over the raw 32-byte sha256 digest of the .tgz; surrounding whitespace is ignored.
type PackageSignature struct {
	Signature []byte
}

// SignPackage signs the sha256 (hex) of a package file.
func SignPackage(priv ed25519.PrivateKey, sha string) PackageSignature {
	digest, _ := hex.DecodeString(sha)
	return PackageSignature{Signature: ed25519.Sign(priv, digest)}
}

// Encode renders the .sig file content.
func (s PackageSignature) Encode() []byte {
	return []byte(base64.StdEncoding.EncodeToString(s.Signature) + "\n")
}

// ParsePackageSignature parses .sig file content.
func ParsePackageSignature(b []byte) (PackageSignature, error) {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(b)))
	if err != nil || len(raw) != ed25519.SignatureSize {
		return PackageSignature{}, errors.New("malformed package signature: want one line of base64 of 64 bytes")
	}
	return PackageSignature{Signature: raw}, nil
}

// VerifyPackage checks that sig signs the digest sha (hex) with one of keys; returns the id of the key that did.
func VerifyPackage(sig PackageSignature, sha string, keys []PublicKey) (string, error) {
	digest, err := hex.DecodeString(sha)
	if err != nil || len(digest) != sha256.Size {
		return "", errors.New("malformed sha256")
	}
	for _, k := range keys {
		if ed25519.Verify(k.Key, digest, sig.Signature) {
			return k.ID, nil
		}
	}
	return "", errors.New("signature does not verify with any trusted key (wrong key or modified file)")
}

// Canonical encodes v as JSON with sorted object keys, no insignificant whitespace and no HTML escaping.
// Dovetail documents contain only strings, integers, booleans, arrays and objects, for which this matches RFC 8785.
func Canonical(v any) ([]byte, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var generic any
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	if err := d.Decode(&generic); err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(generic); err != nil { // maps encode with sorted keys
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

// SignIndex signs the canonical form of an index document (without its signature field).
func SignIndex(priv ed25519.PrivateKey, unsigned any) (keyID, signature string, err error) {
	c, err := Canonical(unsigned)
	if err != nil {
		return "", "", err
	}
	pub := priv.Public().(ed25519.PublicKey)
	return KeyID(pub), base64.StdEncoding.EncodeToString(ed25519.Sign(priv, append([]byte(indexDomain), c...))), nil
}

// VerifyIndex checks an index signature over the canonical form of unsigned.
func VerifyIndex(unsigned any, keyID, signature string, keys []PublicKey) (string, error) {
	c, err := Canonical(unsigned)
	if err != nil {
		return "", err
	}
	return verify(keyID, signature, append([]byte(indexDomain), c...), keys)
}

func verify(keyID, signature string, msg []byte, keys []PublicKey) (string, error) {
	raw, err := base64.StdEncoding.DecodeString(signature)
	if err != nil {
		return "", errors.New("malformed signature")
	}
	for _, k := range keys {
		if k.ID == keyID {
			if ed25519.Verify(k.Key, msg, raw) {
				return k.ID, nil
			}
			return "", fmt.Errorf("signature by key %s does not verify", keyID)
		}
	}
	return "", fmt.Errorf("signed by untrusted key %s", keyID)
}
